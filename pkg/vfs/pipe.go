package vfs

import (
	"io"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
)

const pipeBufSize = 4096

type pipeState struct {
	lock    ksync.SpinLock
	page    uintptr // PMM page backing buf (freed when both ends close)
	buf     []byte
	head    int
	tail    int
	count   int
	rClosed bool
	wClosed bool
}

type pipeEnd struct {
	st      *pipeState
	isWrite bool
	closed  bool
}

// Pipe creates a bounded 4 KiB in-memory ring-buffer pipe returning (reader, writer).
// Buffer memory is backed by a PMM page and returned to the PMM once both ends close.
func Pipe() (File, File) {
	st := &pipeState{}
	if page, ok := mm.AllocPage(); ok {
		st.page = page
		st.buf = unsafe.Slice((*byte)(unsafe.Pointer(page)), pipeBufSize)
	} else {
		st.buf = make([]byte, pipeBufSize)
	}
	r := &pipeEnd{st: st, isWrite: false}
	w := &pipeEnd{st: st, isWrite: true}
	return r, w
}

func (e *pipeEnd) Read(p []byte) (int, error) {
	if e.isWrite {
		return 0, ErrInvalid
	}
	st := e.st
	if len(p) == 0 {
		st.lock.Lock()
		closed := e.closed || st.rClosed
		st.lock.Unlock()
		if closed {
			return 0, ErrClosed
		}
		return 0, nil
	}

	for {
		st.lock.Lock()
		if e.closed || st.rClosed {
			st.lock.Unlock()
			return 0, ErrClosed
		}
		if st.count > 0 {
			n := len(p)
			if n > st.count {
				n = st.count
			}
			// Copy out in up to two contiguous slices around ring wrap.
			first := len(st.buf) - st.tail
			if first > n {
				first = n
			}
			copy(p[:first], st.buf[st.tail:st.tail+first])
			if n > first {
				copy(p[first:n], st.buf[0:n-first])
			}
			st.tail = (st.tail + n) % len(st.buf)
			st.count -= n
			st.lock.Unlock()
			return n, nil
		}
		if st.wClosed {
			st.lock.Unlock()
			return 0, io.EOF
		}
		st.lock.Unlock()
		sched.Yield()
	}
}

func (e *pipeEnd) Write(p []byte) (int, error) {
	if !e.isWrite {
		return 0, ErrInvalid
	}
	st := e.st
	if len(p) == 0 {
		st.lock.Lock()
		closed := e.closed || st.wClosed
		rClosed := st.rClosed
		st.lock.Unlock()
		if closed {
			return 0, ErrClosed
		}
		if rClosed {
			return 0, ErrBrokenPipe
		}
		return 0, nil
	}

	written := 0
	for written < len(p) {
		st.lock.Lock()
		if e.closed || st.wClosed {
			st.lock.Unlock()
			return written, ErrClosed
		}
		if st.rClosed {
			st.lock.Unlock()
			return written, ErrBrokenPipe
		}
		avail := len(st.buf) - st.count
		if avail > 0 {
			n := len(p) - written
			if n > avail {
				n = avail
			}
			first := len(st.buf) - st.head
			if first > n {
				first = n
			}
			copy(st.buf[st.head:st.head+first], p[written:written+first])
			if n > first {
				copy(st.buf[0:n-first], p[written+first:written+n])
			}
			st.head = (st.head + n) % len(st.buf)
			st.count += n
			written += n
			st.lock.Unlock()
			continue
		}
		st.lock.Unlock()
		sched.Yield()
	}
	return written, nil
}

func (e *pipeEnd) Seek(offset int64, whence int) (int64, error) {
	return 0, ErrUnsupported
}

func (e *pipeEnd) Stat() (FileInfo, error) {
	e.st.lock.Lock()
	if e.closed {
		e.st.lock.Unlock()
		return FileInfo{}, ErrClosed
	}
	sz := uint32(e.st.count)
	e.st.lock.Unlock()
	return FileInfo{Name: "pipe", Type: TypePipe, Size: sz}, nil
}

func (e *pipeEnd) Close() error {
	st := e.st
	st.lock.Lock()
	if e.closed {
		st.lock.Unlock()
		return nil
	}
	e.closed = true
	if e.isWrite {
		st.wClosed = true
	} else {
		st.rClosed = true
	}
	freePage := uintptr(0)
	if st.rClosed && st.wClosed && st.page != 0 {
		freePage = st.page
		st.page = 0
		st.buf = nil
	}
	st.lock.Unlock()

	if freePage != 0 {
		mm.FreePage(freePage)
	}
	return nil
}
