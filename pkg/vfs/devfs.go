package vfs

import (
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/term"
	"github.com/JackFurton/operating-system-in-go/pkg/uart"
)

type devFS struct{}

func newDevFS() *devFS {
	return &devFS{}
}

func (d *devFS) Name() string { return "devfs" }

var devNodes = []string{"null", "zero", "tty"}

func (d *devFS) List(path string) ([]Entry, error) {
	if path != "/" {
		return nil, ErrNotDir
	}
	out := make([]Entry, len(devNodes))
	for i, name := range devNodes {
		out[i] = Entry{Name: name, Type: TypeChar, Size: 0}
	}
	return out, nil
}

func (d *devFS) Stat(path string) (Entry, error) {
	if path == "/" {
		return Entry{Name: "dev", Type: TypeDir}, nil
	}
	name := path[1:]
	for _, n := range devNodes {
		if n == name {
			return Entry{Name: name, Type: TypeChar}, nil
		}
	}
	return Entry{}, ErrNotFound
}

func (d *devFS) ReadFile(path string) ([]byte, error) {
	if path == "/" {
		return nil, ErrIsDir
	}
	switch path[1:] {
	case "null":
		return []byte{}, nil
	case "zero":
		return make([]byte, 64), nil
	case "tty":
		return nil, ErrUnsupported
	default:
		return nil, ErrNotFound
	}
}

func (d *devFS) WriteFile(path string, data []byte) error {
	if path == "/" {
		return ErrIsDir
	}
	switch path[1:] {
	case "null", "zero":
		return nil
	case "tty":
		for _, b := range data {
			emitTTY(b)
		}
		return nil
	default:
		return ErrNotFound
	}
}

func (d *devFS) Mkdir(path string) error  { return ErrReadOnly }
func (d *devFS) Remove(path string) error { return ErrReadOnly }

func (d *devFS) Open(path string, flags int) (File, error) {
	if path == "/" {
		return nil, ErrIsDir
	}
	switch path[1:] {
	case "null":
		return &devNullFile{}, nil
	case "zero":
		return &devZeroFile{}, nil
	case "tty":
		return &devTTYFile{}, nil
	default:
		return nil, ErrNotFound
	}
}

func emitTTY(c byte) {
	if kfmt.Sink != nil {
		kfmt.Sink(c)
	} else {
		uart.PutChar(c)
	}
}

// /dev/null
type devNullFile struct{ closed bool }

func (f *devNullFile) Read(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	return 0, io.EOF
}

func (f *devNullFile) Write(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	return len(p), nil
}

func (f *devNullFile) Seek(offset int64, whence int) (int64, error) { return 0, nil }
func (f *devNullFile) Close() error                                 { f.closed = true; return nil }
func (f *devNullFile) Stat() (FileInfo, error) {
	return FileInfo{Name: "null", Type: TypeChar}, nil
}

// /dev/zero
type devZeroFile struct{ closed bool }

func (f *devZeroFile) Read(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func (f *devZeroFile) Write(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	return len(p), nil
}

func (f *devZeroFile) Seek(offset int64, whence int) (int64, error) { return 0, nil }
func (f *devZeroFile) Close() error                                 { f.closed = true; return nil }
func (f *devZeroFile) Stat() (FileInfo, error) {
	return FileInfo{Name: "zero", Type: TypeChar}, nil
}

// /dev/tty
type devTTYFile struct{ closed bool }

func (f *devTTYFile) Read(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	// Block until at least one keystroke arrives, then drain any ready bytes.
	n := 0
	for n == 0 {
		if c, ok := uart.TryReadChar(); ok {
			p[n] = c
			n++
			break
		}
		if c, ok := term.PopKey(); ok {
			p[n] = c
			n++
			break
		}
		sched.Yield()
	}
	for n < len(p) {
		if c, ok := uart.TryReadChar(); ok {
			p[n] = c
			n++
		} else if c, ok := term.PopKey(); ok {
			p[n] = c
			n++
		} else {
			break
		}
	}
	return n, nil
}

func (f *devTTYFile) Write(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	for _, b := range p {
		emitTTY(b)
	}
	return len(p), nil
}

func (f *devTTYFile) Seek(offset int64, whence int) (int64, error) { return 0, ErrUnsupported }
func (f *devTTYFile) Close() error                                 { f.closed = true; return nil }
func (f *devTTYFile) Stat() (FileInfo, error) {
	return FileInfo{Name: "tty", Type: TypeChar}, nil
}
