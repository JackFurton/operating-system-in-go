package virtio

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const (
	evKey uint16 = 1

	// Unified key codes returned by InputDevice.TryReadKey().
	KeyNone      = 0
	KeyUp        = 0x100
	KeyDown      = 0x101
	KeyLeft      = 0x102
	KeyRight     = 0x103
	KeyEsc       = 0x1B
	KeyEnter     = '\n'
	KeyTab       = '\t'
	KeyBackspace = 0x08
)

type virtioInputEvent struct {
	Type  uint16
	Code  uint16
	Value uint32
}

// InputDevice drives a VirtIO MMIO keyboard (`virtio-keyboard-device`).
type InputDevice struct {
	trans   *Transport
	queue   *SplitQueue
	evPage  uintptr
	events  *[QueueSize]virtioInputEvent
	shifted bool
}

// InitKeyboard discovers and initializes a VirtIO MMIO keyboard device.
func InitKeyboard() (*InputDevice, bool) {
	trans, ok := FindDevice(DeviceInput)
	if !ok {
		return nil, false
	}
	if !trans.InitDevice(0) {
		return nil, false
	}
	q, ok := trans.SetupQueue(0)
	if !ok {
		return nil, false
	}
	evPage, ok := mm.AllocPage()
	if !ok {
		return nil, false
	}

	dev := &InputDevice{
		trans:  trans,
		queue:  q,
		evPage: evPage,
		events: (*[QueueSize]virtioInputEvent)(unsafe.Pointer(evPage)),
	}

	// Pre-populate all eventq descriptors so QEMU can push key events anytime.
	for i := uint16(0); i < q.Size; i++ {
		bufAddr := evPage + uintptr(i)*unsafe.Sizeof(virtioInputEvent{})
		q.Desc[i] = VirtqDesc{
			Addr:  uint64(bufAddr),
			Len:   uint32(unsafe.Sizeof(virtioInputEvent{})),
			Flags: DescFlagWrite,
			Next:  0,
		}
		q.Avail.Ring[i] = i
	}
	psci.DSB()
	q.Avail.Idx = q.Size
	psci.DSB()

	trans.SetDriverOK()
	trans.WriteReg32(RegQueueNotify, 0)
	return dev, true
}

// Slot returns the VirtIO MMIO slot index.
func (d *InputDevice) Slot() int { return d.trans.Slot }

// TryReadKey polls the VirtIO input used ring for the next key press.
// Returns (key, true) for printable ASCII or special KeyUp/Down/Left/Right/Esc/Tab.
func (d *InputDevice) TryReadKey() (int, bool) {
	if d == nil {
		return KeyNone, false
	}
	q := d.queue
	for q.LastUsedIdx != q.UsedIdxVolatile() {
		elem := q.Used.Ring[q.LastUsedIdx%q.Size]
		descIdx := uint16(elem.ID)
		ev := d.events[descIdx]
		q.LastUsedIdx++

		// Recycle descriptor back to QEMU immediately.
		q.PushAvail(descIdx)
		d.trans.AckInterrupt()

		if ev.Type != evKey {
			continue
		}
		// Track Shift state (KEY_LEFTSHIFT=42, KEY_RIGHTSHIFT=54).
		if ev.Code == 42 || ev.Code == 54 {
			d.shifted = ev.Value != 0
			continue
		}
		// Only report key-down (1) and key-repeat (2).
		if ev.Value == 0 {
			continue
		}
		if k := translateEvdev(ev.Code, d.shifted); k != KeyNone {
			return k, true
		}
	}
	return KeyNone, false
}

func translateEvdev(code uint16, shift bool) int {
	switch code {
	case 1:
		return KeyEsc
	case 14:
		return KeyBackspace
	case 15:
		return KeyTab
	case 28:
		return KeyEnter
	case 57:
		return ' '
	case 103:
		return KeyUp
	case 108:
		return KeyDown
	case 105:
		return KeyLeft
	case 106:
		return KeyRight
	}

	// Row 1: 1..0
	const row1 = "1234567890-="
	const row1S = "!@#$%^&*()_+"
	if code >= 2 && code <= 13 {
		if shift {
			return int(row1S[code-2])
		}
		return int(row1[code-2])
	}
	// QWERTY row
	const row2 = "qwertyuiop[]"
	const row2S = "QWERTYUIOP{}"
	if code >= 16 && code <= 27 {
		if shift {
			return int(row2S[code-16])
		}
		return int(row2[code-16])
	}
	// ASDF row
	const row3 = "asdfghjkl;'`"
	const row3S = "ASDFGHJKL:\"~"
	if code >= 30 && code <= 41 {
		if shift {
			return int(row3S[code-30])
		}
		return int(row3[code-30])
	}
	// ZXCV row
	const row4 = "\\zxcvbnm,./"
	const row4S = "|ZXCVBNM<>?"
	if code >= 43 && code <= 53 {
		if shift {
			return int(row4S[code-43])
		}
		return int(row4[code-43])
	}
	return KeyNone
}
