package user

import (
	"io"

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

type consoleFile struct {
	isInput bool
}

func (c *consoleFile) Read(p []byte) (int, error) {
	if !c.isInput {
		return 0, vfs.ErrInvalid
	}
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if sched.IsKilled() {
			return 0, vfs.ErrClosed
		}
		if ch, ok := uart.TryReadChar(); ok {
			if ch == 0x04 { // Ctrl-D -> EOF
				return 0, io.EOF
			}
			if ch == '\r' {
				ch = '\n'
			}
			p[0] = ch
			return 1, nil
		}
		if ch, ok := term.PopKey(); ok {
			if ch == 0x04 {
				return 0, io.EOF
			}
			if ch == '\r' {
				ch = '\n'
			}
			p[0] = ch
			return 1, nil
		}
		sched.Yield()
	}
}

func (c *consoleFile) Write(p []byte) (int, error) {
	if c.isInput {
		return 0, vfs.ErrInvalid
	}
	for _, b := range p {
		if kfmt.Sink != nil {
			kfmt.Sink(b)
		} else {
			uart.PutChar(b)
		}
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
