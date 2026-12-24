package shell

import (
	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

// cmdIO routes a command's stdin/stdout/stderr to pipes, files, or the console.
type cmdIO struct {
	in     vfs.File
	out    vfs.File
	errOut vfs.File
	broken bool
}

func consoleIO() *cmdIO {
	return &cmdIO{}
}

func (io *cmdIO) isTTY() bool {
	return io.out == nil
}

func (io *cmdIO) writeBytes(b []byte) {
	if len(b) == 0 || io.broken {
		return
	}
	if io.out != nil {
		off := 0
		for off < len(b) {
			n, err := io.out.Write(b[off:])
			off += n
			if err != nil || n == 0 {
				io.broken = true
				break
			}
		}
		return
	}
	for _, c := range b {
		if kfmt.Sink != nil {
			kfmt.Sink(c)
		}
	}
}

func (io *cmdIO) writeErrBytes(b []byte) {
	if len(b) == 0 {
		return
	}
	if io.errOut != nil {
		off := 0
		for off < len(b) {
			n, err := io.errOut.Write(b[off:])
			off += n
			if err != nil || n == 0 {
				break
			}
		}
		return
	}
	for _, c := range b {
		if kfmt.Sink != nil {
			kfmt.Sink(c)
		}
	}
}

func (io *cmdIO) print(s string) {
	if io.out == nil {
		kfmt.Print(s)
		return
	}
	var buf [256]byte
	for i := 0; i < len(s); i += len(buf) {
		end := i + len(buf)
		if end > len(s) {
			end = len(s)
		}
		n := copy(buf[:], s[i:end])
		io.writeBytes(buf[:n])
	}
}

func (io *cmdIO) println(s string) {
	io.print(s)
	io.writeBytes([]byte{'\n'})
}

func (io *cmdIO) printf(format string, args ...any) {
	if io.out == nil {
		kfmt.Printf(format, args...)
		return
	}
	var w fmtBuf
	w.emit = func(c byte) {
		w.buf[w.n] = c
		w.n++
		if w.n == len(w.buf) {
			io.writeBytes(w.buf[:w.n])
			w.n = 0
		}
	}
	formatTo(&w, format, args...)
	if w.n > 0 {
		io.writeBytes(w.buf[:w.n])
	}
}

func (io *cmdIO) errPrintf(format string, args ...any) {
	if io.errOut == nil {
		kfmt.Printf(format, args...)
		return
	}
	var w fmtBuf
	w.emit = func(c byte) {
		w.buf[w.n] = c
		w.n++
		if w.n == len(w.buf) {
			io.writeErrBytes(w.buf[:w.n])
			w.n = 0
		}
	}
	formatTo(&w, format, args...)
	if w.n > 0 {
		io.writeErrBytes(w.buf[:w.n])
	}
}

func (io *cmdIO) errPrintln(s string) {
	if io.errOut == nil {
		kfmt.Println(s)
		return
	}
	io.errPrintf("%s\n", s)
}

// streamLines reads lines from f (without trailing '\n', stripping '\r') into a
// fixed 4 KiB stack buffer (zero Go-heap churn per line, safe on infinite
// newline-less streams like /dev/zero) and invokes fn. Stops early if fn returns false.
func streamLines(f vfs.File, fn func(line []byte) bool) error {
	var chunk [1024]byte
	var lineBuf [4096]byte
	lineLen := 0
	for {
		n, err := f.Read(chunk[:])
		for i := 0; i < n; i++ {
			b := chunk[i]
			if b == '\n' {
				end := lineLen
				if end > 0 && lineBuf[end-1] == '\r' {
					end--
				}
				if !fn(lineBuf[:end]) {
					return nil
				}
				lineLen = 0
			} else {
				lineBuf[lineLen] = b
				lineLen++
				if lineLen == len(lineBuf) {
					if !fn(lineBuf[:lineLen]) {
						return nil
					}
					lineLen = 0
				}
			}
		}
		if err != nil {
			if err == vfs.EOF {
				if lineLen > 0 {
					end := lineLen
					if lineBuf[end-1] == '\r' {
						end--
					}
					fn(lineBuf[:end])
				}
				return nil
			}
			return err
		}
	}
}

// --- Zero-reflection formatter matching kfmt.Printf verbs ---

type fmtBuf struct {
	buf  [256]byte
	n    int
	emit func(byte)
}

func (w *fmtBuf) emitString(s string) {
	for i := 0; i < len(s); i++ {
		w.emit(s[i])
	}
}

func (w *fmtBuf) emitPadded(s string, width int, pad byte, leftAlign bool) {
	if !leftAlign {
		for i := len(s); i < width; i++ {
			w.emit(pad)
		}
	}
	w.emitString(s)
	if leftAlign {
		for i := len(s); i < width; i++ {
			w.emit(' ')
		}
	}
}

func (w *fmtBuf) emitSigned(v int64, width int, pad byte) {
	var buf [24]byte
	neg := v < 0
	var u uint64
	if neg {
		u = uint64(-(v + 1)) + 1
	} else {
		u = uint64(v)
	}
	pos := len(buf)
	if u == 0 {
		pos--
		buf[pos] = '0'
	} else {
		for u > 0 {
			pos--
			buf[pos] = byte('0' + u%10)
			u /= 10
		}
	}
	total := len(buf) - pos
	if neg {
		total++
	}
	if neg && pad == '0' {
		w.emit('-')
		for i := total; i < width; i++ {
			w.emit('0')
		}
	} else {
		for i := total; i < width; i++ {
			w.emit(pad)
		}
		if neg {
			w.emit('-')
		}
	}
	for i := pos; i < len(buf); i++ {
		w.emit(buf[i])
	}
}

func (w *fmtBuf) emitUnsigned(u uint64, base uint64, upper bool, width int, pad byte, leftAlign bool) {
	const lowerDigits = "0123456789abcdef"
	const upperDigits = "0123456789ABCDEF"
	digits := lowerDigits
	if upper {
		digits = upperDigits
	}
	var buf [64]byte
	pos := len(buf)
	if u == 0 {
		pos--
		buf[pos] = '0'
	} else {
		for u > 0 {
			pos--
			buf[pos] = digits[u%base]
			u /= base
		}
	}
	n := len(buf) - pos
	if !leftAlign {
		for i := n; i < width; i++ {
			w.emit(pad)
		}
	}
	for i := pos; i < len(buf); i++ {
		w.emit(buf[i])
	}
	if leftAlign {
		for i := n; i < width; i++ {
			w.emit(' ')
		}
	}
}

func formatTo(w *fmtBuf, format string, args ...any) {
	argIdx := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			w.emit(format[i])
			continue
		}
		i++
		if i >= len(format) {
			break
		}
		if format[i] == '%' {
			w.emit('%')
			continue
		}
		pad := byte(' ')
		leftAlign := false
		if format[i] == '-' {
			leftAlign = true
			i++
		}
		if i < len(format) && format[i] == '0' && !leftAlign {
			pad = '0'
			i++
		}
		width := 0
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			width = width*10 + int(format[i]-'0')
			i++
		}
		if i >= len(format) {
			break
		}
		verb := format[i]
		if argIdx >= len(args) {
			w.emitString("<missing>")
			continue
		}
		arg := args[argIdx]
		argIdx++

		switch verb {
		case 's':
			switch v := arg.(type) {
			case string:
				w.emitPadded(v, width, pad, leftAlign)
			case []byte:
				w.emitPadded(string(v), width, pad, leftAlign)
			default:
				w.emitString("<bad %s>")
			}
		case 'c':
			switch v := arg.(type) {
			case byte:
				w.emit(v)
			case rune:
				w.emit(byte(v))
			case int:
				w.emit(byte(v))
			default:
				w.emit('?')
			}
		case 't':
			if b, ok := arg.(bool); ok {
				if b {
					w.emitString("true")
				} else {
					w.emitString("false")
				}
			} else {
				w.emitString("<bad %t>")
			}
		case 'd':
			if v, ok := argToInt64(arg); ok {
				w.emitSigned(v, width, pad)
			} else {
				w.emitString("<bad %d>")
			}
		case 'u':
			if v, ok := argToUint64(arg); ok {
				w.emitUnsigned(v, 10, false, width, pad, leftAlign)
			} else {
				w.emitString("<bad %u>")
			}
		case 'x':
			if v, ok := argToUint64(arg); ok {
				w.emitUnsigned(v, 16, false, width, pad, leftAlign)
			} else {
				w.emitString("<bad %x>")
			}
		case 'X':
			if v, ok := argToUint64(arg); ok {
				w.emitUnsigned(v, 16, true, width, pad, leftAlign)
			} else {
				w.emitString("<bad %X>")
			}
		case 'p':
			if v, ok := argToUint64(arg); ok {
				w.emitString("0x")
				if width == 0 {
					width = 16
					pad = '0'
				}
				w.emitUnsigned(v, 16, false, width, pad, false)
			} else {
				w.emitString("<bad %p>")
			}
		default:
			w.emit('%')
			w.emit(verb)
		}
	}
}

func argToInt64(arg any) (int64, bool) {
	switch v := arg.(type) {
	case int:
		return int64(v), true
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case uint:
		return int64(v), true
	case uint8:
		return int64(v), true
	case uint16:
		return int64(v), true
	case uint32:
		return int64(v), true
	case uint64:
		return int64(v), true
	case uintptr:
		return int64(v), true
	default:
		return 0, false
	}
}

func argToUint64(arg any) (uint64, bool) {
	switch v := arg.(type) {
	case uint:
		return uint64(v), true
	case uint8:
		return uint64(v), true
	case uint16:
		return uint64(v), true
	case uint32:
		return uint64(v), true
	case uint64:
		return v, true
	case uintptr:
		return uint64(v), true
	case int:
		return uint64(v), true
	case int8:
		return uint64(v), true
	case int16:
		return uint64(v), true
	case int32:
		return uint64(v), true
	case int64:
		return uint64(v), true
	default:
		return 0, false
	}
}
