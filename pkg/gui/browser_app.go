package gui

import (
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
	"github.com/JackFurton/operating-system-in-go/pkg/virtio"
)

const (
	webMaxLines   = 320
	webMaxLineLen = 80
	webMaxRaw     = 32 * 1024
	webMaxHist    = 16
	webLineH      = 13
)

type webLineKind uint8

const (
	webLineText webLineKind = iota
	webLineH1
	webLineH2
	webLineH3
	webLineBullet
	webLineCode
	webLineRule
	webLineBlank
)

type webLine struct {
	text [webMaxLineLen]byte
	len  uint8
	kind webLineKind
}

type webBookmark struct {
	label string
	url   string
}

var webBookmarks = [4]webBookmark{
	{label: "about:status", url: "about:status"},
	{label: "README.txt", url: "file:///README.txt"},
	{label: "127.0.0.1/", url: "http://127.0.0.1/"},
	{label: "/api/status", url: "http://127.0.0.1/api/status"},
}

type browserState struct {
	loaded     bool
	urlBuf     [192]byte
	urlLen     int
	urlCur     int
	urlScroll  int
	urlFocused bool

	// Navigation history.
	hist      [webMaxHist][192]byte
	histLen   [webMaxHist]int
	histCount int
	histIdx   int

	// Rendered document lines.
	pageTitle    [64]byte
	pageTitleLen int
	lines        [webMaxLines]webLine
	lineCount    int
	scrollY      int

	// Status bar state.
	status    [80]byte
	statusLen int
	statusErr bool
	loading   bool

	// Static raw payload buffer (for file:// and copied HTTP responses).
	rawBuf [webMaxRaw]byte

	// Async background HTTP fetch state guarded by fetchLock.
	fetchLock      ksync.SpinLock
	fetchActive    bool
	pendingReq     bool
	fetchDone      bool
	reqGen         uint32
	reqURL         [192]byte
	reqURLLen      int
	respGen        uint32
	respStatus     int
	respTotalBytes int
	respBody       [webMaxRaw]byte
	respBodyLen    int
	respErr        [64]byte
	respErrLen     int
}

// Stored in static .bss to maintain zero leaking-heap churn.
var webState browserState

func (d *Desktop) webInit() {
	if webState.loaded {
		return
	}
	webState.loaded = true
	webState.histIdx = -1
	d.webNavigate("about:status", true)
}

func (d *Desktop) webSetURL(u string) {
	n := len(u)
	if n > len(webState.urlBuf) {
		n = len(webState.urlBuf)
	}
	copy(webState.urlBuf[:n], u[:n])
	webState.urlLen = n
	webState.urlCur = n
	webState.urlScroll = 0
}

func (d *Desktop) webSetStatus(msg []byte, isErr bool) {
	n := len(msg)
	if n > len(webState.status) {
		n = len(webState.status)
	}
	copy(webState.status[:n], msg[:n])
	webState.statusLen = n
	webState.statusErr = isErr
}

func (d *Desktop) webSetStatusStr(msg string, isErr bool) {
	n := len(msg)
	if n > len(webState.status) {
		n = len(webState.status)
	}
	copy(webState.status[:n], msg[:n])
	webState.statusLen = n
	webState.statusErr = isErr
}

func (d *Desktop) webPushHist(u []byte) {
	if len(u) == 0 {
		return
	}
	// Don't push duplicate if identical to current entry.
	if webState.histIdx >= 0 && webState.histIdx < webState.histCount {
		cur := webState.hist[webState.histIdx][:webState.histLen[webState.histIdx]]
		if bytesEq(cur, u) {
			return
		}
	}
	if webState.histIdx+1 >= webMaxHist {
		for i := 0; i < webMaxHist-1; i++ {
			webState.hist[i] = webState.hist[i+1]
			webState.histLen[i] = webState.histLen[i+1]
		}
		webState.histIdx = webMaxHist - 1
	} else {
		webState.histIdx++
	}
	n := len(u)
	if n > len(webState.hist[webState.histIdx]) {
		n = len(webState.hist[webState.histIdx])
	}
	copy(webState.hist[webState.histIdx][:n], u[:n])
	webState.histLen[webState.histIdx] = n
	webState.histCount = webState.histIdx + 1
}

func (d *Desktop) webClearDoc() {
	webState.lineCount = 0
	webState.scrollY = 0
	webState.pageTitleLen = 0
}

func (d *Desktop) webAddLine(kind webLineKind, text []byte) {
	if webState.lineCount >= webMaxLines {
		return
	}
	dst := &webState.lines[webState.lineCount]
	dst.kind = kind
	n := len(text)
	if n > webMaxLineLen {
		n = webMaxLineLen
	}
	copy(dst.text[:n], text[:n])
	dst.len = uint8(n)
	webState.lineCount++
}

func (d *Desktop) webAddLineStr(kind webLineKind, s string) {
	if webState.lineCount >= webMaxLines {
		return
	}
	dst := &webState.lines[webState.lineCount]
	dst.kind = kind
	n := len(s)
	if n > webMaxLineLen {
		n = webMaxLineLen
	}
	copy(dst.text[:n], s[:n])
	dst.len = uint8(n)
	webState.lineCount++
}

func (d *Desktop) webWrapCols() int {
	_, _, _, _, _, _, vpW, _, _, _, _, _, _ := d.webLayout(&d.wins[appBrowser])
	cols := (vpW - 18) / 8
	if cols < 20 {
		cols = 20
	}
	if cols > webMaxLineLen {
		cols = webMaxLineLen
	}
	return cols
}

func (d *Desktop) webAddWrapped(kind webLineKind, text []byte, maxCols int) {
	if maxCols < 8 {
		maxCols = 8
	}
	if maxCols > webMaxLineLen {
		maxCols = webMaxLineLen
	}
	// Trim leading/trailing spaces for prose (preserve for code).
	start, end := 0, len(text)
	if kind != webLineCode {
		for start < end && text[start] == ' ' {
			start++
		}
		for end > start && text[end-1] == ' ' {
			end--
		}
	}
	if start >= end {
		if kind == webLineCode {
			d.webAddLine(webLineCode, nil)
		}
		return
	}
	cur := start
	first := true
	for cur < end && webState.lineCount < webMaxLines {
		chunkEnd := cur + maxCols
		if chunkEnd >= end {
			chunkEnd = end
		} else if kind != webLineCode {
			split := chunkEnd
			for split > cur+maxCols/2 && text[split-1] != ' ' {
				split--
			}
			if split > cur+maxCols/2 {
				chunkEnd = split
			}
		}
		rowEnd := chunkEnd
		if kind != webLineCode {
			for rowEnd > cur && text[rowEnd-1] == ' ' {
				rowEnd--
			}
		}
		lineKind := kind
		if kind == webLineBullet && !first {
			// Continuation lines of a bullet stay neatly indented.
			var tmp [webMaxLineLen]byte
			tmp[0] = ' '
			tmp[1] = ' '
			n := copy(tmp[2:], text[cur:rowEnd])
			d.webAddLine(webLineText, tmp[:2+n])
		} else {
			d.webAddLine(lineKind, text[cur:rowEnd])
		}
		first = false
		cur = chunkEnd
		if kind != webLineCode {
			for cur < end && text[cur] == ' ' {
				cur++
			}
		}
	}
}

func (d *Desktop) webNavigate(raw string, pushHist bool) {
	// Trim surrounding whitespace.
	s, e := 0, len(raw)
	for s < e && (raw[s] == ' ' || raw[s] == '\t') {
		s++
	}
	for e > s && (raw[e-1] == ' ' || raw[e-1] == '\t') {
		e--
	}
	if s >= e {
		return
	}
	u := raw[s:e]
	d.webSetURL(u)
	if pushHist {
		d.webPushHist(webState.urlBuf[:webState.urlLen])
	}

	// Cancel any pending stale async fetch result.
	webState.fetchLock.Lock()
	webState.reqGen++
	webState.fetchDone = false
	webState.pendingReq = false
	webState.fetchLock.Unlock()
	webState.loading = false

	if u == "about:status" || u == "about:home" {
		d.webRenderAboutStatus()
		d.markDirtyWindow(appBrowser)
		return
	}
	if len(u) >= 7 && eqFoldPrefix(u, "file://") {
		d.webLoadFile(u[7:])
		d.markDirtyWindow(appBrowser)
		return
	}
	if len(u) >= 7 && eqFoldPrefix(u, "http://") {
		// Normalize scheme to lowercase "http://" for pkg/net.HTTPGet.
		copy(webState.urlBuf[:7], "http://")
		d.webStartHTTPFetch(webState.urlBuf[:webState.urlLen])
		d.markDirtyWindow(appBrowser)
		return
	}
	if len(u) >= 8 && eqFoldPrefix(u, "https://") {
		d.webClearDoc()
		d.webAddLineStr(webLineH1, "Unsupported Scheme")
		d.webAddLineStr(webLineText, "GoOS Browser supports http://, file://, and about:status.")
		d.webAddLineStr(webLineText, "TLS/HTTPS is not enabled in bare-metal mode.")
		d.webSetStatusStr("Unsupported scheme (use http://)", true)
		d.markDirtyWindow(appBrowser)
		return
	}
	// Bare host/path -> prepend http:// automatically.
	var prefixed [192]byte
	n := copy(prefixed[:], "http://")
	n += copy(prefixed[n:], u)
	copy(webState.urlBuf[:n], prefixed[:n])
	webState.urlLen = n
	webState.urlCur = n
	d.webStartHTTPFetch(webState.urlBuf[:webState.urlLen])
	d.markDirtyWindow(appBrowser)
}

func (d *Desktop) webRenderAboutStatus() {
	d.webClearDoc()
	cols := d.webWrapCols()
	var b fmtBuf

	d.webAddLineStr(webLineH1, "GoOS Live System & Network Status")
	b.reset()
	b.str("GoOS v")
	b.str(d.Version)
	b.str(" | AArch64 Bare-Metal | 4-Core SMP + MMU + VFS + TCP/IP")
	d.webAddWrapped(webLineText, b.bytes(), cols)
	d.webAddLine(webLineRule, nil)

	// SMP Cores section.
	d.webAddLineStr(webLineH2, "SMP Cortex-A53 Cores")
	snap := smp.Snapshot()
	b.reset()
	b.str("Online: ")
	b.u64(uint64(smp.OnlineCount()))
	b.ch('/')
	b.u64(uint64(smp.MaxCores))
	b.str(" cores | Uptime: ")
	b.u64(timer.UptimeMs() / 1000)
	b.str("s | IRQs: ")
	b.u64(trap.TotalIRQs())
	d.webAddWrapped(webLineBullet, b.bytes(), cols-2)

	for cid := 0; cid < smp.MaxCores; cid++ {
		cs := sched.GetCPUStats(cid)
		b.reset()
		b.str("CPU")
		b.u64(uint64(cid))
		if snap[cid].Online != 0 {
			b.str(" ONLINE  ticks=")
		} else {
			b.str(" OFFLINE ticks=")
		}
		b.u64(cs.Ticks)
		b.str(" sw=")
		b.u64(cs.Switches)
		b.str(" jobs=")
		b.u64(snap[cid].JobsDone)
		d.webAddLine(webLineCode, b.bytes())
	}

	// Memory & Scheduler section.
	d.webAddLine(webLineBlank, nil)
	d.webAddLineStr(webLineH2, "Memory & Scheduler")
	pm := mm.Stats()
	hp := mm.GetHeapStats()
	tasks := sched.Tasks()
	b.reset()
	b.str("PMM RAM: ")
	b.u64((pm.UsedPages * 4) / 1024)
	b.ch('/')
	b.u64((pm.TotalPages * 4) / 1024)
	b.str(" MiB used | Kernel Heap: ")
	b.u64(hp.UsedBytes / 1024)
	b.ch('/')
	b.u64(hp.TotalBytes / 1024)
	b.str(" KiB")
	d.webAddWrapped(webLineBullet, b.bytes(), cols-2)

	b.reset()
	b.str("Tasks: ")
	b.u64(uint64(len(tasks)))
	b.str(" active | Context switches: ")
	b.u64(sched.TotalSwitches())
	d.webAddWrapped(webLineBullet, b.bytes(), cols-2)

	// VFS section.
	d.webAddLine(webLineBlank, nil)
	d.webAddLineStr(webLineH2, "Virtual Filesystem (VFS)")
	d.webAddWrapped(webLineBullet, []byte("/ (GoFS v2 VirtIO-Blk persistent volume)"), cols-2)
	d.webAddWrapped(webLineBullet, []byte("/proc (procfs live kernel telemetry) | /dev (devfs)"), cols-2)

	// Network section.
	d.webAddLine(webLineBlank, nil)
	d.webAddLineStr(webLineH2, "Network Stack (VirtIO-Net)")
	if ns := net.Default(); ns != nil && ns.Dev != nil {
		rx, tx := ns.Dev.Stats()
		b.reset()
		b.str("IPv4: 10.0.2.15 | GW: 10.0.2.2 | DNS: 10.0.2.3")
		d.webAddWrapped(webLineBullet, b.bytes(), cols-2)
		b.reset()
		b.str("RX: ")
		b.u64(rx)
		b.str(" pkts | TX: ")
		b.u64(tx)
		b.str(" pkts | HTTP :80 reqs: ")
		b.u64(ns.HTTPRequests())
		d.webAddWrapped(webLineBullet, b.bytes(), cols-2)
	} else {
		d.webAddWrapped(webLineBullet, []byte("No VirtIO-Net device attached"), cols-2)
	}

	d.webAddLine(webLineBlank, nil)
	d.webAddLineStr(webLineH3, "Quick Tips")
	d.webAddWrapped(webLineBullet, []byte("Click a bookmark above or click URL bar to type a URL"), cols-2)
	d.webAddWrapped(webLineBullet, []byte("Try file:///README.txt, file:///proc/cpuinfo, or http://10.0.2.2:<port>/"), cols-2)

	d.webSetStatusStr("200 OK | about:status (live)", false)
}

func (d *Desktop) webLoadFile(vfsPath string) {
	// Normalize file:///README.txt -> /README.txt.
	for len(vfsPath) > 1 && vfsPath[0] == '/' && vfsPath[1] == '/' {
		vfsPath = vfsPath[1:]
	}
	if len(vfsPath) == 0 || vfsPath[0] != '/' {
		vfsPath = "/" + vfsPath
	}
	clean := vfs.CleanPath(vfsPath)

	d.webClearDoc()
	f, err := vfs.Open(clean, vfs.O_RDONLY)
	if err != nil {
		d.webAddLineStr(webLineH1, "404 File Not Found")
		d.webAddLineStr(webLineText, clean)
		d.webAddLineStr(webLineText, "Check the VFS path or browse files in 4:Files.")
		d.webSetStatusStr("404 File Not Found", true)
		return
	}
	total := 0
	for total < len(webState.rawBuf) {
		n, rerr := f.Read(webState.rawBuf[total:])
		total += n
		if rerr != nil || n == 0 {
			break
		}
	}
	_ = f.Close()

	data := webState.rawBuf[:total]
	if looksLikeHTML(data) {
		d.webRenderHTML(data)
	} else {
		d.webAddLineStr(webLineH1, clean)
		d.webAddLine(webLineRule, nil)
		d.webRenderPlainText(data)
	}

	var b fmtBuf
	b.str("200 LOCAL | ")
	b.u64(uint64(total))
	b.str(" B")
	d.webSetStatus(b.bytes(), false)
}

func (d *Desktop) webStartHTTPFetch(urlBytes []byte) {
	d.webClearDoc()
	d.webAddLineStr(webLineH2, "Fetching HTTP Resource...")
	d.webAddWrapped(webLineCode, urlBytes, d.webWrapCols()-2)
	d.webAddLine(webLineBlank, nil)
	d.webAddLineStr(webLineText, "Running asynchronously in background task (web-fetch).")
	d.webAddLineStr(webLineText, "Desktop windows remain interactive while fetching.")
	d.webSetStatusStr("Fetching...", false)
	webState.loading = true

	webState.fetchLock.Lock()
	webState.reqGen++
	n := len(urlBytes)
	if n > len(webState.reqURL) {
		n = len(webState.reqURL)
	}
	copy(webState.reqURL[:n], urlBytes[:n])
	webState.reqURLLen = n
	webState.pendingReq = true
	webState.fetchDone = false
	needSpawn := !webState.fetchActive
	if needSpawn {
		webState.fetchActive = true
	}
	webState.fetchLock.Unlock()

	if needSpawn {
		tid := sched.Spawn("web-fetch", webFetchWorker)
		if tid == 0 {
			webState.fetchLock.Lock()
			webState.fetchActive = false
			webState.pendingReq = false
			webState.fetchLock.Unlock()
			webState.loading = false
			d.webSetStatusStr("ERR: scheduler task table full", true)
		}
	}
}

// webFetchWorker runs in a spawned kernel task so HTTP/TCP never stalls the GUI compositor.
func webFetchWorker() {
	for {
		var localURL [192]byte
		webState.fetchLock.Lock()
		if !webState.pendingReq {
			webState.fetchActive = false
			webState.fetchLock.Unlock()
			return
		}
		myGen := webState.reqGen
		urlLen := webState.reqURLLen
		copy(localURL[:urlLen], webState.reqURL[:urlLen])
		webState.pendingReq = false
		webState.fetchLock.Unlock()

		code, body, err := net.HTTPGet(string(localURL[:urlLen]))

		webState.fetchLock.Lock()
		if myGen == webState.reqGen {
			webState.respGen = myGen
			webState.respStatus = code
			webState.respTotalBytes = len(body)
			n := len(body)
			if n > len(webState.respBody) {
				n = len(webState.respBody)
			}
			if n > 0 {
				copy(webState.respBody[:n], body[:n])
			}
			webState.respBodyLen = n
			if err != nil {
				emsg := err.Error()
				en := len(emsg)
				if en > len(webState.respErr) {
					en = len(webState.respErr)
				}
				copy(webState.respErr[:en], emsg[:en])
				webState.respErrLen = en
			} else {
				webState.respErrLen = 0
			}
			webState.fetchDone = true
		}
		if !webState.pendingReq {
			webState.fetchActive = false
			webState.fetchLock.Unlock()
			return
		}
		webState.fetchLock.Unlock()
	}
}

// pollBrowserFetch checks whether the async background HTTP fetch completed and renders it.
func (d *Desktop) pollBrowserFetch() {
	webState.fetchLock.Lock()
	if !webState.fetchDone {
		webState.fetchLock.Unlock()
		return
	}
	webState.fetchDone = false
	if webState.respGen != webState.reqGen {
		webState.fetchLock.Unlock()
		return
	}
	code := webState.respStatus
	totalBytes := webState.respTotalBytes
	bodyLen := webState.respBodyLen
	errLen := webState.respErrLen
	var errBuf [64]byte
	if errLen > 0 {
		copy(errBuf[:errLen], webState.respErr[:errLen])
	}
	if bodyLen > 0 {
		copy(webState.rawBuf[:bodyLen], webState.respBody[:bodyLen])
	}
	webState.fetchLock.Unlock()

	webState.loading = false
	d.webClearDoc()

	if errLen > 0 {
		d.webAddLineStr(webLineH1, "HTTP Request Failed")
		d.webAddLine(webLineRule, nil)
		d.webAddWrapped(webLineText, errBuf[:errLen], d.webWrapCols())
		d.webAddLine(webLineBlank, nil)
		d.webAddLineStr(webLineH3, "URL Requested")
		d.webAddWrapped(webLineCode, webState.urlBuf[:webState.urlLen], d.webWrapCols()-2)
		d.webAddLine(webLineBlank, nil)
		d.webAddLineStr(webLineText, "Try about:status, file:///README.txt, or http://10.0.2.2:<port>/")

		var b fmtBuf
		b.str("ERR: ")
		b.rawTrunc(errBuf[:errLen], 56)
		d.webSetStatus(b.bytes(), true)
	} else {
		data := webState.rawBuf[:bodyLen]
		if looksLikeHTML(data) {
			d.webRenderHTML(data)
		} else {
			d.webRenderPlainText(data)
		}

		var b fmtBuf
		b.u64(uint64(code))
		b.ch(' ')
		b.str(httpReason(code))
		b.str(" | ")
		b.u64(uint64(totalBytes))
		b.str(" B")
		if bodyLen < totalBytes {
			b.str(" (trunc)")
		}
		d.webSetStatus(b.bytes(), code >= 400)
	}

	if d.wins[appBrowser].Open && !d.wins[appBrowser].Minimized {
		d.markDirtyWindow(appBrowser)
	}
}

func httpReason(code int) string {
	switch code {
	case 200:
		return "OK"
	case 201:
		return "Created"
	case 204:
		return "No Content"
	case 301:
		return "Moved"
	case 302:
		return "Found"
	case 304:
		return "Not Modified"
	case 400:
		return "Bad Request"
	case 403:
		return "Forbidden"
	case 404:
		return "Not Found"
	case 500:
		return "Server Error"
	default:
		return "HTTP"
	}
}

func looksLikeHTML(data []byte) bool {
	limit := len(data)
	if limit > 512 {
		limit = 512
	}
	for i := 0; i < limit; i++ {
		if data[i] != '<' {
			continue
		}
		rem := data[i+1 : limit]
		if hasPrefixFoldBytes(rem, "!doctype") ||
			hasPrefixFoldBytes(rem, "html") ||
			hasPrefixFoldBytes(rem, "head") ||
			hasPrefixFoldBytes(rem, "body") ||
			hasPrefixFoldBytes(rem, "h1") ||
			hasPrefixFoldBytes(rem, "h2") ||
			hasPrefixFoldBytes(rem, "p>") ||
			hasPrefixFoldBytes(rem, "p ") ||
			hasPrefixFoldBytes(rem, "div") ||
			hasPrefixFoldBytes(rem, "pre") ||
			hasPrefixFoldBytes(rem, "ul") ||
			hasPrefixFoldBytes(rem, "title") {
			return true
		}
	}
	return false
}

func (d *Desktop) webRenderPlainText(data []byte) {
	cols := d.webWrapCols()
	pos := 0
	var lineBuf [256]byte
	for pos < len(data) && webState.lineCount < webMaxLines {
		nl := pos
		for nl < len(data) && data[nl] != '\n' {
			nl++
		}
		rawEnd := nl
		if rawEnd > pos && data[rawEnd-1] == '\r' {
			rawEnd--
		}
		ln := 0
		for i := pos; i < rawEnd && ln < len(lineBuf); i++ {
			ch := data[i]
			if ch == '\t' {
				for sp := 0; sp < 2 && ln < len(lineBuf); sp++ {
					lineBuf[ln] = ' '
					ln++
				}
			} else if ch >= 0x20 && ch < 0x7F {
				lineBuf[ln] = ch
				ln++
			}
		}
		if ln == 0 {
			d.webAddLine(webLineBlank, nil)
		} else {
			d.webAddWrapped(webLineText, lineBuf[:ln], cols)
		}
		if nl < len(data) {
			pos = nl + 1
		} else {
			pos = len(data)
		}
	}
}

// webRenderHTML parses HTML into styled lines with zero heap allocations.
func (d *Desktop) webRenderHTML(data []byte) {
	cols := d.webWrapCols()

	var curBuf [512]byte
	curLen := 0
	curKind := webLineText

	inTitle := false
	inSkip := false // inside <script> or <style>
	inPre := false
	heading := 0
	inBullet := false

	flush := func() {
		if curLen == 0 {
			return
		}
		kind := curKind
		maxC := cols
		if kind == webLineBullet {
			maxC = cols - 2
		} else if kind == webLineCode {
			maxC = cols - 2
		}
		d.webAddWrapped(kind, curBuf[:curLen], maxC)
		curLen = 0
		if inBullet {
			inBullet = false
			curKind = webLineText
		}
	}

	addBlank := func() {
		if webState.lineCount > 0 && webState.lines[webState.lineCount-1].kind != webLineBlank {
			d.webAddLine(webLineBlank, nil)
		}
	}

	emitChar := func(ch byte) {
		if inTitle {
			if webState.pageTitleLen < len(webState.pageTitle) && ch >= 0x20 && ch < 0x7F {
				webState.pageTitle[webState.pageTitleLen] = ch
				webState.pageTitleLen++
			}
			return
		}
		if inSkip {
			return
		}
		if inPre {
			if ch == '\r' {
				return
			}
			if ch == '\n' {
				d.webAddWrapped(webLineCode, curBuf[:curLen], cols-2)
				curLen = 0
				return
			}
			if ch == '\t' {
				for sp := 0; sp < 2 && curLen < len(curBuf); sp++ {
					curBuf[curLen] = ' '
					curLen++
				}
				return
			}
			if ch >= 0x20 && ch < 0x7F && curLen < len(curBuf) {
				curBuf[curLen] = ch
				curLen++
			}
			return
		}
		// Collapse whitespace in normal flow.
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			if curLen > 0 && curBuf[curLen-1] != ' ' && curLen < len(curBuf) {
				curBuf[curLen] = ' '
				curLen++
			}
			return
		}
		if ch < 0x20 || ch >= 0x7F {
			return
		}
		if curLen < len(curBuf) {
			curBuf[curLen] = ch
			curLen++
		}
		if curLen >= len(curBuf)-16 {
			flush()
		}
	}

	i := 0
	for i < len(data) && webState.lineCount < webMaxLines {
		ch := data[i]

		// Handle HTML tags & comments.
		if ch == '<' {
			// HTML comment <!-- ... -->
			if i+3 < len(data) && data[i+1] == '!' && data[i+2] == '-' && data[i+3] == '-' {
				i += 4
				for i+2 < len(data) && !(data[i] == '-' && data[i+1] == '-' && data[i+2] == '>') {
					i++
				}
				if i+2 < len(data) {
					i += 3
				} else {
					i = len(data)
				}
				continue
			}

			j := i + 1
			for j < len(data) && data[j] != '>' {
				j++
			}
			tagRaw := data[i+1 : j]
			if j < len(data) {
				i = j + 1
			} else {
				i = len(data)
			}

			// Extract tag name and closing flag.
			ts := 0
			for ts < len(tagRaw) && (tagRaw[ts] == ' ' || tagRaw[ts] == '\t') {
				ts++
			}
			closing := false
			if ts < len(tagRaw) && tagRaw[ts] == '/' {
				closing = true
				ts++
			}
			te := ts
			for te < len(tagRaw) && tagRaw[te] != ' ' && tagRaw[te] != '\t' && tagRaw[te] != '/' && tagRaw[te] != '\r' && tagRaw[te] != '\n' {
				te++
			}
			tag := tagRaw[ts:te]

			switch {
			case eqFoldBytes(tag, "title"):
				if !closing {
					inTitle = true
					webState.pageTitleLen = 0
				} else {
					inTitle = false
				}
			case eqFoldBytes(tag, "script") || eqFoldBytes(tag, "style"):
				inSkip = !closing
			case eqFoldBytes(tag, "h1"):
				if !closing {
					flush()
					addBlank()
					heading = 1
					curKind = webLineH1
				} else {
					flush()
					heading = 0
					curKind = webLineText
				}
			case eqFoldBytes(tag, "h2"):
				if !closing {
					flush()
					addBlank()
					heading = 2
					curKind = webLineH2
				} else {
					flush()
					heading = 0
					curKind = webLineText
				}
			case eqFoldBytes(tag, "h3") || eqFoldBytes(tag, "h4"):
				if !closing {
					flush()
					addBlank()
					heading = 3
					curKind = webLineH3
				} else {
					flush()
					heading = 0
					curKind = webLineText
				}
			case eqFoldBytes(tag, "p") || eqFoldBytes(tag, "div") || eqFoldBytes(tag, "tr") || eqFoldBytes(tag, "section") || eqFoldBytes(tag, "header") || eqFoldBytes(tag, "footer"):
				flush()
				if !closing && eqFoldBytes(tag, "p") {
					addBlank()
				}
				if heading == 0 && !inPre {
					curKind = webLineText
				}
			case eqFoldBytes(tag, "br"):
				flush()
			case eqFoldBytes(tag, "hr"):
				flush()
				d.webAddLine(webLineRule, nil)
			case eqFoldBytes(tag, "ul") || eqFoldBytes(tag, "ol"):
				flush()
				if !closing {
					addBlank()
				}
			case eqFoldBytes(tag, "li"):
				flush()
				if !closing {
					inBullet = true
					curKind = webLineBullet
				} else {
					inBullet = false
					curKind = webLineText
				}
			case eqFoldBytes(tag, "pre"):
				if !closing {
					flush()
					addBlank()
					inPre = true
					curKind = webLineCode
				} else {
					if curLen > 0 {
						d.webAddWrapped(webLineCode, curBuf[:curLen], cols-2)
						curLen = 0
					}
					inPre = false
					curKind = webLineText
					addBlank()
				}
			case eqFoldBytes(tag, "code"):
				if !inPre {
					if !closing && curLen == 0 && heading == 0 && !inBullet {
						curKind = webLineCode
					} else if closing && curKind == webLineCode {
						flush()
						curKind = webLineText
					}
				}
			}
			continue
		}

		// Handle basic HTML entities (&amp;, &lt;, &gt;, &quot;, &apos;, &nbsp;, &#NNN;).
		if ch == '&' {
			semi := -1
			for k := i + 1; k < len(data) && k <= i+10; k++ {
				if data[k] == ';' {
					semi = k
					break
				}
				if data[k] == ' ' || data[k] == '<' || data[k] == '&' {
					break
				}
			}
			if semi > i+1 {
				ent := data[i+1 : semi]
				decoded, ok := decodeHTMLEntity(ent)
				if ok {
					emitChar(decoded)
					i = semi + 1
					continue
				}
			}
		}

		emitChar(ch)
		i++
	}
	if inPre && curLen > 0 {
		d.webAddWrapped(webLineCode, curBuf[:curLen], cols-2)
	} else {
		flush()
	}

	if webState.lineCount == 0 {
		if webState.pageTitleLen > 0 {
			d.webAddLine(webLineH1, webState.pageTitle[:webState.pageTitleLen])
		} else {
			d.webAddLineStr(webLineText, "(empty HTML document)")
		}
	}
}

func decodeHTMLEntity(ent []byte) (byte, bool) {
	switch {
	case eqFoldBytes(ent, "amp"):
		return '&', true
	case eqFoldBytes(ent, "lt"):
		return '<', true
	case eqFoldBytes(ent, "gt"):
		return '>', true
	case eqFoldBytes(ent, "quot"):
		return '"', true
	case eqFoldBytes(ent, "apos"):
		return '\'', true
	case eqFoldBytes(ent, "nbsp"):
		return ' ', true
	case eqFoldBytes(ent, "bull") || eqFoldBytes(ent, "middot"):
		return '*', true
	case eqFoldBytes(ent, "mdash") || eqFoldBytes(ent, "ndash"):
		return '-', true
	}
	if len(ent) >= 2 && ent[0] == '#' {
		val := 0
		if ent[1] == 'x' || ent[1] == 'X' {
			if len(ent) < 3 {
				return 0, false
			}
			for i := 2; i < len(ent); i++ {
				c := ent[i]
				var d int
				switch {
				case c >= '0' && c <= '9':
					d = int(c - '0')
				case c >= 'a' && c <= 'f':
					d = int(c-'a') + 10
				case c >= 'A' && c <= 'F':
					d = int(c-'A') + 10
				default:
					return 0, false
				}
				val = val*16 + d
				if val > 0x10FFFF {
					return 0, false
				}
			}
		} else {
			for i := 1; i < len(ent); i++ {
				if ent[i] < '0' || ent[i] > '9' {
					return 0, false
				}
				val = val*10 + int(ent[i]-'0')
				if val > 0x10FFFF {
					return 0, false
				}
			}
		}
		if val >= 0x20 && val < 0x7F {
			return byte(val), true
		}
		if val == 0xA0 {
			return ' ', true
		}
		return '*', true
	}
	return 0, false
}

func eqFoldBytes(a []byte, lowerTarget string) bool {
	if len(a) != len(lowerTarget) {
		return false
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func hasPrefixFoldBytes(a []byte, lowerPrefix string) bool {
	if len(a) < len(lowerPrefix) {
		return false
	}
	return eqFoldBytes(a[:len(lowerPrefix)], lowerPrefix)
}

func eqFoldPrefix(s, lowerPrefix string) bool {
	if len(s) < len(lowerPrefix) {
		return false
	}
	for i := 0; i < len(lowerPrefix); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func bytesEq(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func bytesEqStr(a []byte, s string) bool {
	if len(a) != len(s) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] != s[i] {
			return false
		}
	}
	return true
}

func (d *Desktop) webLayout(w *Window) (tbY, bmY, urlX, urlW, vpX, vpY, vpW, vpH, sbX, sbY, sbW, sbH, stY int) {
	cx, cy, cw, ch := w.clientRect()
	tbY = cy + 5
	bmY = cy + 29
	urlX = cx + 80
	urlW = cw - 80 - 38
	if urlW < 60 {
		urlW = 60
	}
	sbW = 14
	stH := 18
	vpX = cx + 6
	vpY = cy + 51
	vpW = cw - sbW - 16
	vpH = ch - 51 - stH - 8
	sbX = vpX + vpW + 4
	sbY = vpY
	sbH = vpH
	stY = vpY + vpH + 4
	return
}

func (d *Desktop) webVisRows(w *Window) int {
	_, _, _, _, _, _, _, vpH, _, _, _, _, _ := d.webLayout(w)
	r := (vpH - 10) / webLineH
	if r < 1 {
		r = 1
	}
	return r
}

func (d *Desktop) webClampScroll(w *Window) {
	visRows := d.webVisRows(w)
	maxScroll := webState.lineCount - visRows
	if maxScroll < 0 {
		maxScroll = 0
	}
	if webState.scrollY < 0 {
		webState.scrollY = 0
	}
	if webState.scrollY > maxScroll {
		webState.scrollY = maxScroll
	}
}

func (d *Desktop) webBookmarkRect(w *Window, idx int) (x, y, bw, bh int) {
	cx, _, _, _ := w.clientRect()
	_, bmY, _, _, _, _, _, _, _, _, _, _, _ := d.webLayout(w)
	curX := cx + 6
	for i := 0; i < len(webBookmarks); i++ {
		pw := len(webBookmarks[i].label)*8 + 6
		if i == idx {
			return curX, bmY, pw, 18
		}
		curX += pw + 3
	}
	return curX, bmY, 0, 18
}

func (d *Desktop) drawBrowser(w *Window) {
	d.webInit()
	c := d.Canvas
	cx, _, cw, _ := w.clientRect()
	tbY, _, urlX, urlW, vpX, vpY, vpW, vpH, sbX, sbY, sbW, sbH, stY := d.webLayout(w)
	visRows := d.webVisRows(w)
	var b fmtBuf

	// 1. Top Toolbar: [<] [Home] [URL input] [Go].
	backX, backW := cx+6, 24
	canBack := webState.histIdx > 0
	backBg := colBtnDark
	backFg := colMuted
	if canBack {
		backFg = colCyan
		if pointInRect(d.ptrX, d.ptrY, backX, tbY, backW, 20) && d.windowAt(d.ptrX, d.ptrY) == appBrowser {
			backBg = colSurface2
		}
	}
	c.FillRoundedRect(backX, tbY, backW, 20, 4, backBg)
	c.DrawRect(backX, tbY, backW, 20, colSurface2)
	c.DrawChar(backX+8, tbY+6, '<', backFg, 1)

	homeX, homeW := cx+34, 42
	homeBg := colBtnDark
	if pointInRect(d.ptrX, d.ptrY, homeX, tbY, homeW, 20) && d.windowAt(d.ptrX, d.ptrY) == appBrowser {
		homeBg = colSurface2
	}
	c.FillRoundedRect(homeX, tbY, homeW, 20, 4, homeBg)
	c.DrawRect(homeX, tbY, homeW, 20, colSurface2)
	c.DrawText(homeX+5, tbY+6, "Home", colTeal, 1)

	// URL input box.
	urlBorder := colSurface2
	if webState.urlFocused && w.ID == d.focusedWin {
		urlBorder = colBlue
	}
	c.FillRoundedRect(urlX, tbY, urlW, 20, 4, colPanelBg)
	c.DrawRect(urlX, tbY, urlW, 20, urlBorder)

	urlVisCols := (urlW - 10) / 8
	if urlVisCols < 4 {
		urlVisCols = 4
	}
	if webState.urlCur < webState.urlScroll {
		webState.urlScroll = webState.urlCur
	}
	if webState.urlCur > webState.urlScroll+urlVisCols {
		webState.urlScroll = webState.urlCur - urlVisCols
	}
	if webState.urlScroll < 0 {
		webState.urlScroll = 0
	}
	uEnd := webState.urlScroll + urlVisCols
	if uEnd > webState.urlLen {
		uEnd = webState.urlLen
	}
	if webState.urlScroll < uEnd {
		c.DrawBytes(urlX+5, tbY+6, webState.urlBuf[webState.urlScroll:uEnd], colTextBright, 1)
	}
	if webState.urlFocused && w.ID == d.focusedWin && d.cursorBlink {
		curPx := urlX + 5 + (webState.urlCur-webState.urlScroll)*8
		if curPx < urlX+urlW-3 {
			c.FillRect(curPx, tbY+4, 2, 12, colBlue)
		}
	}

	// [Go] button.
	goX, goW := urlX+urlW+4, 28
	goBg := colBtnDark
	if pointInRect(d.ptrX, d.ptrY, goX, tbY, goW, 20) && d.windowAt(d.ptrX, d.ptrY) == appBrowser {
		goBg = colSurface2
	}
	c.FillRoundedRect(goX, tbY, goW, 20, 4, goBg)
	c.DrawRect(goX, tbY, goW, 20, colBlue)
	c.DrawText(goX+6, tbY+6, "Go", colBlue, 1)

	// 2. Quick Bookmarks Bar.
	for i := 0; i < len(webBookmarks); i++ {
		bx, by, bw, bh := d.webBookmarkRect(w, i)
		if bx+bw > cx+cw-4 {
			break
		}
		active := bytesEqStr(webState.urlBuf[:webState.urlLen], webBookmarks[i].url)
		hover := pointInRect(d.ptrX, d.ptrY, bx, by, bw, bh) && d.windowAt(d.ptrX, d.ptrY) == appBrowser
		bg := uint32(0x161826)
		fg := colSubtext
		border := uint32(0x292C3E)
		if active {
			bg = 0x232B44
			fg = colBlue
			border = colBlue
		} else if hover {
			bg = colSurface2
			fg = colTextBright
		}
		c.FillRoundedRect(bx, by, bw, bh, 3, bg)
		c.DrawRect(bx, by, bw, bh, border)
		c.DrawText(bx+3, by+5, webBookmarks[i].label, fg, 1)
	}

	// 3. Styled Document Viewport.
	c.FillRect(vpX, vpY, vpW, vpH, 0x0F121D)
	c.DrawRect(vpX, vpY, vpW, vpH, colSurface2)

	for r := 0; r < visRows; r++ {
		li := webState.scrollY + r
		if li >= webState.lineCount {
			break
		}
		ln := &webState.lines[li]
		ry := vpY + 6 + r*webLineH

		switch ln.kind {
		case webLineH1:
			c.DrawBytes(vpX+8, ry, ln.text[:ln.len], colCyan, 1)
			c.FillRect(vpX+8, ry+10, vpW-16, 1, colBlue)
		case webLineH2:
			c.DrawBytes(vpX+8, ry+1, ln.text[:ln.len], colTeal, 1)
			ulW := int(ln.len) * 8
			if ulW > vpW-16 {
				ulW = vpW - 16
			}
			c.FillRect(vpX+8, ry+10, ulW, 1, 0x2F4B52)
		case webLineH3:
			c.DrawBytes(vpX+8, ry+1, ln.text[:ln.len], colYellow, 1)
		case webLineBullet:
			c.FillCircle(vpX+13, ry+4, 2, colPeach)
			c.DrawBytes(vpX+22, ry+1, ln.text[:ln.len], colText, 1)
		case webLineCode:
			c.FillRect(vpX+6, ry-1, vpW-12, webLineH, 0x161B2C)
			c.FillRect(vpX+6, ry-1, 2, webLineH, colMauve)
			c.DrawBytes(vpX+12, ry+1, ln.text[:ln.len], colGreen, 1)
		case webLineRule:
			c.FillRect(vpX+8, ry+5, vpW-16, 1, colSurface2)
		case webLineBlank:
			// Empty spacing row.
		default:
			c.DrawBytes(vpX+8, ry+1, ln.text[:ln.len], colText, 1)
		}
	}

	// 4. Vertical Scrollbar.
	c.FillRect(sbX, sbY, sbW, sbH, colPanelBg)
	c.DrawRect(sbX, sbY, sbW, sbH, colSurface2)
	c.FillRect(sbX+1, sbY+1, sbW-2, 16, colBtnDark)
	c.DrawChar(sbX+3, sbY+5, '^', colBlue, 1)
	dnY := sbY + sbH - 17
	c.FillRect(sbX+1, dnY, sbW-2, 16, colBtnDark)
	c.DrawChar(sbX+3, dnY+4, 'v', colBlue, 1)

	trackY := sbY + 18
	trackH := sbH - 36
	if trackH > 8 {
		thumbH := trackH
		maxScroll := webState.lineCount - visRows
		if maxScroll > 0 {
			thumbH = (trackH * visRows) / webState.lineCount
			if thumbH < 16 {
				thumbH = 16
			}
			if thumbH > trackH {
				thumbH = trackH
			}
		}
		thumbY := trackY
		if maxScroll > 0 {
			thumbY = trackY + ((trackH - thumbH) * webState.scrollY) / maxScroll
		}
		thumbCol := colSurface2
		if w.ID == d.focusedWin {
			thumbCol = colBlue
		}
		c.FillRoundedRect(sbX+2, thumbY, sbW-4, thumbH, 3, thumbCol)
	}

	// 5. Bottom Status Bar.
	c.FillRect(cx+6, stY, cw-12, 16, 0x151724)
	c.DrawRect(cx+6, stY, cw-12, 16, colSurface2)

	dotCol := colGreen
	stFg := colSubtext
	if webState.loading {
		dotCol = colYellow
		stFg = colYellow
	} else if webState.statusErr {
		dotCol = colRed
		stFg = colRed
	}
	c.FillCircle(cx+14, stY+8, 3, dotCol)
	b.reset()
	b.rawTrunc(webState.status[:webState.statusLen], (cw-110)/8)
	c.DrawBytes(cx+22, stY+4, b.bytes(), stFg, 1)

	// Right-side line range indicator.
	b.reset()
	if webState.lineCount > 0 {
		first := webState.scrollY + 1
		last := webState.scrollY + visRows
		if last > webState.lineCount {
			last = webState.lineCount
		}
		b.u64(uint64(first))
		b.ch('-')
		b.u64(uint64(last))
		b.ch('/')
		b.u64(uint64(webState.lineCount))
	} else {
		b.str("0/0")
	}
	rx := cx + cw - 12 - b.n*8
	c.DrawBytes(rx, stY+4, b.bytes(), colMuted, 1)
}

func (d *Desktop) handleBrowserClick(w *Window, px, py int) {
	d.webInit()
	cx, _, _, _ := w.clientRect()
	tbY, _, urlX, urlW, _, _, _, _, sbX, sbY, sbW, sbH, _ := d.webLayout(w)

	// [Back] button.
	if pointInRect(px, py, cx+6, tbY, 24, 20) {
		webState.urlFocused = false
		if webState.histIdx > 0 {
			webState.histIdx--
			u := string(webState.hist[webState.histIdx][:webState.histLen[webState.histIdx]])
			d.webNavigate(u, false)
		}
		return
	}
	// [Home] button.
	if pointInRect(px, py, cx+34, tbY, 42, 20) {
		webState.urlFocused = false
		d.webNavigate("about:status", true)
		return
	}
	// URL bar click -> focus URL bar & place cursor.
	if pointInRect(px, py, urlX, tbY, urlW, 20) {
		webState.urlFocused = true
		col := (px - (urlX + 5) + 4) / 8
		if col < 0 {
			col = 0
		}
		pos := webState.urlScroll + col
		if pos > webState.urlLen {
			pos = webState.urlLen
		}
		webState.urlCur = pos
		d.cursorBlink = true
		d.lastBlinkMs = timer.UptimeMs()
		d.markDirtyWindow(appBrowser)
		return
	}
	// [Go] button.
	if pointInRect(px, py, urlX+urlW+4, tbY, 28, 20) {
		webState.urlFocused = false
		d.webNavigate(string(webState.urlBuf[:webState.urlLen]), true)
		return
	}

	// Quick bookmarks bar clicks.
	for i := 0; i < len(webBookmarks); i++ {
		bx, by, bw, bh := d.webBookmarkRect(w, i)
		if pointInRect(px, py, bx, by, bw, bh) {
			webState.urlFocused = false
			d.webNavigate(webBookmarks[i].url, true)
			return
		}
	}

	// Clicking elsewhere unfocuses URL bar.
	if webState.urlFocused {
		webState.urlFocused = false
		d.markDirtyWindow(appBrowser)
	}

	// Vertical scrollbar click.
	if pointInRect(px, py, sbX, sbY, sbW, sbH) {
		visRows := d.webVisRows(w)
		if py < sbY+18 {
			webState.scrollY -= 3
		} else if py >= sbY+sbH-18 {
			webState.scrollY += 3
		} else {
			mid := sbY + sbH/2
			if py < mid {
				webState.scrollY -= visRows - 2
			} else {
				webState.scrollY += visRows - 2
			}
		}
		d.webClampScroll(w)
		d.markDirtyWindow(appBrowser)
	}
}

func (d *Desktop) handleBrowserWheel(w *Window, delta int) {
	d.webInit()
	if delta > 0 {
		webState.scrollY -= delta * 3
	} else if delta < 0 {
		webState.scrollY += (-delta) * 3
	}
	d.webClampScroll(w)
	d.markDirtyWindow(appBrowser)
}

func (d *Desktop) handleBrowserKey(k int, mods uint8) {
	d.webInit()
	w := &d.wins[appBrowser]

	// Ctrl-L focuses and selects/clears URL bar convenience.
	if k == 0x0C || (mods&virtio.ModCtrl != 0 && (k == 'l' || k == 'L')) {
		webState.urlFocused = true
		webState.urlCur = webState.urlLen
		d.cursorBlink = true
		d.lastBlinkMs = timer.UptimeMs()
		d.markDirtyWindow(appBrowser)
		return
	}

	if webState.urlFocused {
		d.cursorBlink = true
		d.lastBlinkMs = timer.UptimeMs()

		// Ctrl-U clears the URL bar cleanly.
		if k == 0x15 || (mods&virtio.ModCtrl != 0 && (k == 'u' || k == 'U')) {
			webState.urlLen = 0
			webState.urlCur = 0
			webState.urlScroll = 0
			d.markDirtyWindow(appBrowser)
			return
		}

		switch k {
		case virtio.KeyEnter:
			webState.urlFocused = false
			d.webNavigate(string(webState.urlBuf[:webState.urlLen]), true)
			return
		case virtio.KeyLeft:
			if webState.urlCur > 0 {
				webState.urlCur--
			}
		case virtio.KeyRight:
			if webState.urlCur < webState.urlLen {
				webState.urlCur++
			}
		case virtio.KeyHome:
			webState.urlCur = 0
		case virtio.KeyEnd:
			webState.urlCur = webState.urlLen
		case virtio.KeyBackspace:
			if webState.urlCur > 0 {
				copy(webState.urlBuf[webState.urlCur-1:webState.urlLen-1], webState.urlBuf[webState.urlCur:webState.urlLen])
				webState.urlLen--
				webState.urlCur--
			}
		case virtio.KeyDelete:
			if webState.urlCur < webState.urlLen {
				copy(webState.urlBuf[webState.urlCur:webState.urlLen-1], webState.urlBuf[webState.urlCur+1:webState.urlLen])
				webState.urlLen--
			}
		default:
			if k >= 0x20 && k < 0x7F && webState.urlLen < len(webState.urlBuf) {
				for i := webState.urlLen; i > webState.urlCur; i-- {
					webState.urlBuf[i] = webState.urlBuf[i-1]
				}
				webState.urlBuf[webState.urlCur] = byte(k)
				webState.urlLen++
				webState.urlCur++
			}
		}
		d.markDirtyWindow(appBrowser)
		return
	}

	// Page navigation when URL bar is NOT focused.
	visRows := d.webVisRows(w)
	switch k {
	case virtio.KeyUp, 'k', 'K':
		webState.scrollY--
	case virtio.KeyDown, 'j', 'J':
		webState.scrollY++
	case virtio.KeyPageUp:
		webState.scrollY -= visRows - 2
	case virtio.KeyPageDown, ' ':
		webState.scrollY += visRows - 2
	case virtio.KeyHome:
		webState.scrollY = 0
	case virtio.KeyEnd:
		webState.scrollY = webState.lineCount
	case virtio.KeyBackspace:
		if webState.histIdx > 0 {
			webState.histIdx--
			u := string(webState.hist[webState.histIdx][:webState.histLen[webState.histIdx]])
			d.webNavigate(u, false)
			return
		}
	case 'r', 'R':
		d.webNavigate(string(webState.urlBuf[:webState.urlLen]), false)
		return
	case 'l', 'L':
		webState.urlFocused = true
		webState.urlCur = webState.urlLen
		d.cursorBlink = true
		d.lastBlinkMs = timer.UptimeMs()
		d.markDirtyWindow(appBrowser)
		return
	}
	d.webClampScroll(w)
	d.markDirtyWindow(appBrowser)
}
