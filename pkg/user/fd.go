package user

import (
	"errors"
	"io"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	MaxFDs       = 16
	maxOpenFiles = MaxProcs * MaxFDs
	maxDirFiles  = 32
)

// openFile is a refcounted kernel file description shared across dup2() and
// inherited child FDs. Stored in a static pool to avoid leaking-heap churn.
type openFile struct {
	inUse bool
	refs  int32
	file  vfs.File
}

var (
	openFiles    [maxOpenFiles]openFile
	openFileLock ksync.SpinLock

	defaultConsoleIn  = &consoleFile{isInput: true}
	defaultConsoleOut = &consoleFile{isInput: false}

	dirFiles    [maxDirFiles]dirFile
	dirFileLock ksync.SpinLock
)

func allocOpenFile(f vfs.File) *openFile {
	if f == nil {
		return nil
	}
	openFileLock.Lock()
	for i := 0; i < maxOpenFiles; i++ {
		if !openFiles[i].inUse {
			openFiles[i] = openFile{
				inUse: true,
				refs:  1,
				file:  f,
			}
			of := &openFiles[i]
			openFileLock.Unlock()
			return of
		}
	}
	openFileLock.Unlock()
	return nil
}

func (of *openFile) incRef() {
	if of == nil {
		return
	}
	openFileLock.Lock()
	of.refs++
	openFileLock.Unlock()
}

func (of *openFile) release() {
	if of == nil {
		return
	}
	var toClose vfs.File
	openFileLock.Lock()
	if of.inUse && of.refs > 0 {
		of.refs--
		if of.refs == 0 {
			toClose = of.file
			of.file = nil
			of.inUse = false
		}
	}
	openFileLock.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
}

// discardOpenFile releases an openFile slot without closing the underlying vfs.File
// (used when SpawnELFIO fails before launching so caller retains ownership).
func (of *openFile) discardWithoutClose() {
	if of == nil {
		return
	}
	openFileLock.Lock()
	if of.inUse && of.refs > 0 {
		of.refs--
		if of.refs == 0 {
			of.file = nil
			of.inUse = false
		}
	}
	openFileLock.Unlock()
}

func closeAllFDs(p *userProc) {
	for i := 0; i < MaxFDs; i++ {
		if p.fds[i] != nil {
			of := p.fds[i]
			p.fds[i] = nil
			of.release()
		}
	}
}

func allocFD(p *userProc, of *openFile) int {
	for i := 0; i < MaxFDs; i++ {
		if p.fds[i] == nil {
			p.fds[i] = of
			return i
		}
	}
	return -1
}

func allocTwoFDs(p *userProc) (int, int, bool) {
	first := -1
	for i := 0; i < MaxFDs; i++ {
		if p.fds[i] == nil {
			if first < 0 {
				first = i
			} else {
				return first, i, true
			}
		}
	}
	return -1, -1, false
}

func getFD(p *userProc, fd uint64) *openFile {
	if fd >= MaxFDs {
		return nil
	}
	return p.fds[fd]
}

// initStdFDs initializes fd 0, 1, 2 from raw vfs.File handles (using console
// defaults for any nil handle) and deduplicates identical handles so dup/close
// refcounts remain accurate.
func initStdFDs(stdin, stdout, stderr vfs.File) ([3]*openFile, bool) {
	var out [3]*openFile
	raws := [3]vfs.File{stdin, stdout, stderr}
	defaults := [3]vfs.File{defaultConsoleIn, defaultConsoleOut, defaultConsoleOut}

	for i := 0; i < 3; i++ {
		f := raws[i]
		if f == nil {
			f = defaults[i]
		}
		// Deduplicate matching non-nil handles across 0/1/2.
		var shared *openFile
		for j := 0; j < i; j++ {
			if out[j] != nil && out[j].file == f {
				shared = out[j]
				break
			}
		}
		if shared != nil {
			shared.incRef()
			out[i] = shared
			continue
		}
		of := allocOpenFile(f)
		if of == nil {
			for j := 0; j < i; j++ {
				out[j].discardWithoutClose()
			}
			return [3]*openFile{}, false
		}
		out[i] = of
	}
	return out, true
}

// --- Console fallback vfs.File ---

var errConsoleIntr = errors.New("console read interrupted by Ctrl-C")

type consoleFile struct {
	isInput  bool
	lock     ksync.SpinLock
	reading  bool
	readyBuf [512]byte
	readyPos int
	readyLen int
	lastCR   bool
}

func (c *consoleFile) waitKey() uintptr {
	return uintptr(unsafe.Pointer(&c.reading))
}

func (c *consoleFile) releaseReader() {
	c.lock.Lock()
	c.reading = false
	wk := c.waitKey()
	c.lock.Unlock()
	sched.WakeOne(wk)
}

func consolePutChar(b byte) {
	if kfmt.Sink != nil {
		kfmt.Sink(b)
	} else {
		uart.PutChar(b)
	}
}

func (c *consoleFile) Read(p []byte) (int, error) {
	if !c.isInput {
		return 0, vfs.ErrInvalid
	}
	if len(p) == 0 {
		return 0, nil
	}

	// Serialize concurrent EL0 console readers across SMP cores so only one
	// reader at a time touches uart.TryReadChar() / term.PopKey() / readyBuf.
	// Never hold c.lock across blocking waits.
	c.lock.Lock()
	for c.reading {
		if sched.IsKilled() {
			c.lock.Unlock()
			return 0, vfs.ErrClosed
		}
		c.lock.SleepOn(c.waitKey())
		c.lock.Lock()
	}
	if sched.IsKilled() {
		c.lock.Unlock()
		return 0, vfs.ErrClosed
	}
	c.reading = true

	// Drain any buffered remainder from the previous line without blocking.
	if c.readyPos < c.readyLen {
		n := copy(p, c.readyBuf[c.readyPos:c.readyLen])
		c.readyPos += n
		if c.readyPos >= c.readyLen {
			c.readyPos = 0
			c.readyLen = 0
		}
		c.reading = false
		wk := c.waitKey()
		c.lock.Unlock()
		sched.WakeOne(wk)
		return n, nil
	}
	lastCR := c.lastCR
	c.lock.Unlock()

	defer c.releaseReader()

	// Canonical interactive line-reading loop (NEVER holds any SpinLock while yielding).
	var line [512]byte
	lineLen := 0
	for {
		if sched.IsKilled() {
			return 0, vfs.ErrClosed
		}
		var ch byte
		var ok bool
		// Only pop from UART's IRQ-filled ring buffer when Buffered() > 0 so we
		// never race with Core 0's PL011 IRQ handler draining the hardware FIFO.
		if uart.Buffered() > 0 {
			ch, ok = uart.TryReadChar()
		}
		if !ok {
			ch, ok = term.PopKey()
		}
		if !ok {
			sched.SleepMs(2)
			continue
		}

		// Swallow LF immediately following CR (handles CRLF serial streams cleanly).
		if ch == '\n' && lastCR {
			lastCR = false
			c.lock.Lock()
			c.lastCR = false
			c.lock.Unlock()
			continue
		}
		lastCR = false

		switch ch {
		case 0x03: // Ctrl-C: echo ^C, discard current line, return -EINTR.
			consolePutChar('^')
			consolePutChar('C')
			consolePutChar('\n')
			c.lock.Lock()
			c.lastCR = false
			c.lock.Unlock()
			return 0, errConsoleIntr

		case 0x04: // Ctrl-D: EOF on empty line, or flush buffered characters mid-line.
			c.lock.Lock()
			c.lastCR = false
			c.lock.Unlock()
			if lineLen == 0 {
				return 0, io.EOF
			}
			goto done

		case '\r', '\n':
			isCR := ch == '\r'
			consolePutChar('\n')
			if lineLen < len(line) {
				line[lineLen] = '\n'
				lineLen++
			}
			c.lock.Lock()
			c.lastCR = isCR
			c.lock.Unlock()
			goto done

		case '\b', 0x7f: // Backspace / DEL
			if lineLen > 0 {
				lineLen--
				consolePutChar('\b')
				consolePutChar(' ')
				consolePutChar('\b')
			}

		case 0x15: // Ctrl-U: erase current line
			for lineLen > 0 {
				lineLen--
				consolePutChar('\b')
				consolePutChar(' ')
				consolePutChar('\b')
			}

		default:
			if (ch >= 0x20 && ch < 0x7F) || ch == '\t' {
				if lineLen < len(line)-1 {
					line[lineLen] = ch
					lineLen++
					consolePutChar(ch)
				}
			}
		}
	}

done:
	n := copy(p, line[:lineLen])
	if n < lineLen {
		c.lock.Lock()
		rem := copy(c.readyBuf[:], line[n:lineLen])
		c.readyPos = 0
		c.readyLen = rem
		c.lock.Unlock()
	}
	return n, nil
}

func (c *consoleFile) Write(p []byte) (int, error) {
	if c.isInput {
		return 0, vfs.ErrInvalid
	}
	for _, b := range p {
		consolePutChar(b)
	}
	return len(p), nil
}

func (c *consoleFile) Seek(offset int64, whence int) (int64, error) {
	return 0, vfs.ErrUnsupported
}

func (c *consoleFile) Close() error {
	return nil
}

func (c *consoleFile) Stat() (vfs.FileInfo, error) {
	return vfs.FileInfo{Name: "console", Type: vfs.TypeChar}, nil
}

// --- Directory vfs.File handle for SYS_OPEN + SYS_GETDENTS ---

type dirFile struct {
	inUse   bool
	closed  bool
	path    string
	entries []vfs.Entry
	cursor  int
}

func openDirFile(path string) (*dirFile, error) {
	clean := vfs.CleanPath(path)
	entries, err := vfs.List(clean)
	if err != nil {
		return nil, err
	}
	dirFileLock.Lock()
	for i := 0; i < maxDirFiles; i++ {
		if !dirFiles[i].inUse {
			dirFiles[i] = dirFile{
				inUse:   true,
				closed:  false,
				path:    clean,
				entries: entries,
				cursor:  0,
			}
			df := &dirFiles[i]
			dirFileLock.Unlock()
			return df, nil
		}
	}
	dirFileLock.Unlock()
	return nil, vfs.ErrNoSpace
}

func (d *dirFile) Read(p []byte) (int, error) {
	dirFileLock.Lock()
	closed := d.closed
	dirFileLock.Unlock()
	if closed {
		return 0, vfs.ErrClosed
	}
	return 0, vfs.ErrIsDir
}

func (d *dirFile) Write(p []byte) (int, error) {
	dirFileLock.Lock()
	closed := d.closed
	dirFileLock.Unlock()
	if closed {
		return 0, vfs.ErrClosed
	}
	return 0, vfs.ErrIsDir
}

func (d *dirFile) Seek(offset int64, whence int) (int64, error) {
	dirFileLock.Lock()
	defer dirFileLock.Unlock()
	if d.closed {
		return 0, vfs.ErrClosed
	}
	if offset == 0 && whence == vfs.SeekStart {
		d.cursor = 0
		return 0, nil
	}
	return 0, vfs.ErrInvalid
}

func (d *dirFile) Stat() (vfs.FileInfo, error) {
	dirFileLock.Lock()
	closed := d.closed
	path := d.path
	dirFileLock.Unlock()
	if closed {
		return vfs.FileInfo{}, vfs.ErrClosed
	}
	return vfs.Stat(path)
}

func (d *dirFile) Close() error {
	dirFileLock.Lock()
	if d.closed {
		dirFileLock.Unlock()
		return nil
	}
	d.closed = true
	d.entries = nil
	d.path = ""
	d.cursor = 0
	d.inUse = false
	dirFileLock.Unlock()
	return nil
}

func (d *dirFile) nextEntries(maxCount int) []vfs.Entry {
	dirFileLock.Lock()
	if d.closed || maxCount <= 0 || d.cursor >= len(d.entries) {
		dirFileLock.Unlock()
		return nil
	}
	start := d.cursor
	end := start + maxCount
	if end > len(d.entries) {
		end = len(d.entries)
	}
	out := d.entries[start:end]
	d.cursor = end
	dirFileLock.Unlock()
	return out
}
