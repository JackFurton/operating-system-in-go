// Package kfmt provides zero-allocation formatted output directly to the kernel
// console (PL011 UART). It avoids Go's heavy reflection-based fmt package so it
// is safe to call during early boot, inside interrupt handlers, and on panics.
package kfmt

import "github.com/JackFurton/operating-system-in-go/pkg/uart"

// Sink is a low-level output function; defaults to uart.PutChar.
// Later milestones can mirror output to the graphical terminal as well.
var Sink func(byte) = uart.PutChar

func emit(c byte) {
	if Sink != nil {
		Sink(c)
	}
}

func emitString(s string) {
	for i := 0; i < len(s); i++ {
		emit(s[i])
	}
}

// Print writes a plain string to the kernel console.
func Print(s string) {
	emitString(s)
}

// Println writes a string followed by a newline.
func Println(s string) {
	emitString(s)
	emit('\n')
}

// Printf formats according to a format specifier and writes to the kernel console.
// Supported verbs: %s, %c, %d, %u, %x, %X, %p, %b, %t, %%.
// Optional zero/space width prefix (e.g., %08x, %16x, %4d).
func Printf(format string, args ...any) {
	argIdx := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			emit(format[i])
			continue
		}
		i++
		if i >= len(format) {
			break
		}
		if format[i] == '%' {
			emit('%')
			continue
		}

		// Parse optional flags (-, 0) and width.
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
			emitString("<missing>")
			continue
		}
		arg := args[argIdx]
		argIdx++

		switch verb {
		case 's':
			switch v := arg.(type) {
			case string:
				emitPadded(v, width, pad, leftAlign)
			case []byte:
				if !leftAlign {
					for p := len(v); p < width; p++ {
						emit(pad)
					}
				}
				for _, b := range v {
					emit(b)
				}
				if leftAlign {
					for p := len(v); p < width; p++ {
						emit(' ')
					}
				}
			default:
				emitString("<bad %s>")
			}
		case 'c':
			switch v := arg.(type) {
			case byte:
				emit(v)
			case rune:
				emit(byte(v))
			case int:
				emit(byte(v))
			default:
				emit('?')
			}
		case 't':
			if b, ok := arg.(bool); ok {
				if b {
					emitString("true")
				} else {
					emitString("false")
				}
			} else {
				emitString("<bad %t>")
			}
		case 'd':
			v, ok := toInt64(arg)
			if !ok {
				emitString("<bad %d>")
				continue
			}
			emitSigned(v, width, pad)
		case 'u':
			v, ok := toUint64(arg)
			if !ok {
				emitString("<bad %u>")
				continue
			}
			emitUnsigned(v, 10, false, width, pad)
		case 'x':
			v, ok := toUint64(arg)
			if !ok {
				emitString("<bad %x>")
				continue
			}
			emitUnsigned(v, 16, false, width, pad)
		case 'X':
			v, ok := toUint64(arg)
			if !ok {
				emitString("<bad %X>")
				continue
			}
			emitUnsigned(v, 16, true, width, pad)
		case 'p':
			v, ok := toUint64(arg)
			if !ok {
				emitString("<bad %p>")
				continue
			}
			emitString("0x")
			if width == 0 {
				width = 16
				pad = '0'
			}
			emitUnsigned(v, 16, false, width, pad)
		case 'b':
			v, ok := toUint64(arg)
			if !ok {
				emitString("<bad %b>")
				continue
			}
			emitUnsigned(v, 2, false, width, pad)
		default:
			emit('%')
			emit(verb)
		}
	}
}

func emitPadded(s string, width int, pad byte, leftAlign bool) {
	if !leftAlign {
		for i := len(s); i < width; i++ {
			emit(pad)
		}
	}
	emitString(s)
	if leftAlign {
		for i := len(s); i < width; i++ {
			emit(' ')
		}
	}
}

func emitSigned(v int64, width int, pad byte) {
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

	digits := len(buf) - pos
	total := digits
	if neg {
		total++
	}

	if neg && pad == '0' {
		emit('-')
		for i := total; i < width; i++ {
			emit('0')
		}
	} else {
		for i := total; i < width; i++ {
			emit(pad)
		}
		if neg {
			emit('-')
		}
	}

	for i := pos; i < len(buf); i++ {
		emit(buf[i])
	}
}

func emitUnsigned(u uint64, base uint64, upper bool, width int, pad byte) {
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
	for i := n; i < width; i++ {
		emit(pad)
	}
	for i := pos; i < len(buf); i++ {
		emit(buf[i])
	}
}

func toInt64(arg any) (int64, bool) {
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

func toUint64(arg any) (uint64, bool) {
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
