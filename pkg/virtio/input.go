package virtio

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const (
	// VirtIO input config select values (VIRTIO 1.2 §5.8.4).
	virtioInputCfgUnset   byte = 0x00
	virtioInputCfgIDName  byte = 0x01
	virtioInputCfgEvBits  byte = 0x11
	virtioInputCfgAbsInfo byte = 0x12

	// Linux evdev event types.
	evSyn uint16 = 0
	evKey uint16 = 1
	evRel uint16 = 2
	evAbs uint16 = 3

	// Linux evdev relative / absolute axis codes.
	relX     uint16 = 0
	relY     uint16 = 1
	relWheel uint16 = 8

	absX uint16 = 0
	absY uint16 = 1

	// Linux evdev pointer button codes.
	btnLeft   uint16 = 0x110 // 272
	btnRight  uint16 = 0x111 // 273
	btnMiddle uint16 = 0x112 // 274

	// Unified key codes returned by InputDevice.TryReadKey().
	KeyNone      = 0
	KeyUp        = 0x100
	KeyDown      = 0x101
	KeyLeft      = 0x102
	KeyRight     = 0x103
	KeyPageUp    = 0x104
	KeyPageDown  = 0x105
	KeyHome      = 0x106
	KeyEnd       = 0x107
	KeyDelete    = 0x108
	KeyEsc       = 0x1B
	KeyEnter     = '\n'
	KeyTab       = '\t'
	KeyBackspace = 0x08

	// Keyboard modifier bitmask returned by InputDevice.Modifiers().
	ModShift uint8 = 1 << 0
	ModCtrl  uint8 = 1 << 1
	ModAlt   uint8 = 1 << 2

	// Pointer button bitmask in PointerData.Buttons / Pressed / Released.
	BtnLeft   uint8 = 1 << 0
	BtnRight  uint8 = 1 << 1
	BtnMiddle uint8 = 1 << 2

	// Upper bound on VirtIO input ring events drained per poll call to prevent livelock.
	maxInputDrain = 64
)

type virtioInputEvent struct {
	Type  uint16
	Code  uint16
	Value uint32
}

// PointerData holds the latest scaled pointer position, button state, button edges, and scroll wheel delta.
type PointerData struct {
	X        int
	Y        int
	Buttons  uint8
	Pressed  uint8
	Released uint8
	Wheel    int
	Present  bool
}

type inputSubDev struct {
	trans  *Transport
	queue  *SplitQueue
	evPage uintptr
	events *[QueueSize]virtioInputEvent
}

// InputDevice drives VirtIO MMIO keyboard (`virtio-keyboard-device`) and
// optional pointer/tablet (`virtio-tablet-device` / `virtio-mouse-device`).
type InputDevice struct {
	lock ksync.SpinLock
	kbd  *inputSubDev
	ptr  *inputSubDev

	// Keyboard modifier tracking.
	shiftL bool
	shiftR bool
	ctrlL  bool
	ctrlR  bool
	altL   bool
	altR   bool

	// Pointer / tablet state.
	ptrIsAbs   bool
	absMinX    uint32
	absMaxX    uint32
	absMinY    uint32
	absMaxY    uint32
	screenW    int
	screenH    int
	ptrX       int
	ptrY       int
	ptrButtons uint8
}

var (
	defaultInputBuf InputDevice
	defaultInput    *InputDevice
	kbdSubBuf       inputSubDev
	ptrSubBuf       inputSubDev
)

func initSubDev(trans *Transport, dst *inputSubDev) bool {
	if !trans.InitDevice(0) {
		return false
	}
	q, ok := trans.SetupQueue(0)
	if !ok {
		return false
	}
	evPage, ok := mm.AllocPage()
	if !ok {
		return false
	}

	*dst = inputSubDev{
		trans:  trans,
		queue:  q,
		evPage: evPage,
		events: (*[QueueSize]virtioInputEvent)(unsafe.Pointer(evPage)),
	}

	// Pre-populate all eventq descriptors so QEMU can push input events anytime.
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
	return true
}

func queryInputEvBits(t *Transport, evType byte) byte {
	t.WriteConfig8(0, virtioInputCfgEvBits)
	t.WriteConfig8(1, evType)
	psci.DSB()
	return t.ReadConfig8(2)
}

func hasInputEvBit(t *Transport, evType byte, code int) bool {
	sz := queryInputEvBits(t, evType)
	byteIdx := code / 8
	if int(sz) <= byteIdx {
		return false
	}
	b := t.ReadConfig8(8 + uintptr(byteIdx))
	return (b & (1 << uint(code%8))) != 0
}

func queryAbsInfo(t *Transport, axis byte) (minVal, maxVal uint32, ok bool) {
	t.WriteConfig8(0, virtioInputCfgAbsInfo)
	t.WriteConfig8(1, axis)
	psci.DSB()
	sz := t.ReadConfig8(2)
	if sz < 8 {
		return 0, 32767, false
	}
	minVal = t.ReadConfig32(8)
	maxVal = t.ReadConfig32(12)
	if maxVal <= minVal {
		return 0, 32767, false
	}
	return minVal, maxVal, true
}

func resetInputConfig(t *Transport) {
	t.WriteConfig8(0, virtioInputCfgUnset)
	t.WriteConfig8(1, 0)
	psci.DSB()
}

// InitInput discovers and initializes all VirtIO MMIO input devices
// (keyboard + tablet/mouse pointer) using VIRTIO_INPUT_CFG_EV_BITS and ABS_INFO.
func InitInput() (*InputDevice, bool) {
	if defaultInput != nil {
		return defaultInput, true
	}

	transports := FindAllDevices(DeviceInput)
	if len(transports) == 0 {
		return nil, false
	}

	defaultInputBuf = InputDevice{
		absMinX: 0,
		absMaxX: 32767,
		absMinY: 0,
		absMaxY: 32767,
		screenW: 800,
		screenH: 600,
		ptrX:    395,
		ptrY:    268,
	}

	var kbdTrans *Transport
	var ptrTrans *Transport
	var ptrAbs bool
	var fallbackTrans *Transport

	for _, t := range transports {
		isAbsPtr := hasInputEvBit(t, byte(evAbs), int(absX)) && hasInputEvBit(t, byte(evAbs), int(absY))
		isRelPtr := hasInputEvBit(t, byte(evRel), int(relX)) && hasInputEvBit(t, byte(evRel), int(relY))
		// KEY_A (30) or KEY_ENTER (28) identifies a keyboard vs tablet/mouse button-only device.
		isKbd := hasInputEvBit(t, byte(evKey), 30) || hasInputEvBit(t, byte(evKey), 28)

		if isAbsPtr && ptrTrans == nil {
			minX, maxX, _ := queryAbsInfo(t, byte(absX))
			minY, maxY, _ := queryAbsInfo(t, byte(absY))
			defaultInputBuf.absMinX = minX
			defaultInputBuf.absMaxX = maxX
			defaultInputBuf.absMinY = minY
			defaultInputBuf.absMaxY = maxY
			ptrTrans = t
			ptrAbs = true
		} else if isRelPtr && !isKbd && ptrTrans == nil {
			ptrTrans = t
			ptrAbs = false
		} else if isKbd && kbdTrans == nil {
			kbdTrans = t
		} else if fallbackTrans == nil {
			fallbackTrans = t
		}
		resetInputConfig(t)
	}

	if kbdTrans == nil && fallbackTrans != nil {
		kbdTrans = fallbackTrans
	}

	if kbdTrans != nil {
		if initSubDev(kbdTrans, &kbdSubBuf) {
			defaultInputBuf.kbd = &kbdSubBuf
		}
	}
	if ptrTrans != nil {
		if initSubDev(ptrTrans, &ptrSubBuf) {
			defaultInputBuf.ptr = &ptrSubBuf
			defaultInputBuf.ptrIsAbs = ptrAbs
		}
	}

	if defaultInputBuf.kbd == nil && defaultInputBuf.ptr == nil {
		return nil, false
	}

	defaultInput = &defaultInputBuf
	return defaultInput, true
}

// InitKeyboard discovers and initializes VirtIO MMIO keyboard and pointer/tablet
// devices. Backwards-compatible entry point called by kernel/main.go.
func InitKeyboard() (*InputDevice, bool) {
	return InitInput()
}

// PollPointer polls the active VirtIO pointer/tablet device (if attached).
func PollPointer() (PointerData, bool) {
	if defaultInput == nil {
		return PointerData{}, false
	}
	return defaultInput.PollPointer()
}

// PointerState returns the current pointer state without polling new events.
func PointerState() PointerData {
	if defaultInput == nil {
		return PointerData{X: 395, Y: 268}
	}
	return defaultInput.PointerState()
}

// Slot returns the primary VirtIO MMIO slot index (keyboard slot, or pointer slot if keyboard-less).
func (d *InputDevice) Slot() int {
	if d == nil {
		return -1
	}
	if d.kbd != nil {
		return d.kbd.trans.Slot
	}
	if d.ptr != nil {
		return d.ptr.trans.Slot
	}
	return -1
}

// HasKeyboard reports whether a VirtIO keyboard device is initialized.
func (d *InputDevice) HasKeyboard() bool {
	return d != nil && d.kbd != nil
}

// HasPointer reports whether a VirtIO tablet/mouse pointer device is initialized.
func (d *InputDevice) HasPointer() bool {
	return d != nil && d.ptr != nil
}

// PointerSlot returns the VirtIO MMIO slot index of the pointer device, or -1 if absent.
func (d *InputDevice) PointerSlot() int {
	if d == nil || d.ptr == nil {
		return -1
	}
	return d.ptr.trans.Slot
}

// SetPointerBounds sets the target screen dimensions used to scale absolute tablet coordinates.
func (d *InputDevice) SetPointerBounds(width, height int) {
	if d == nil || width <= 0 || height <= 0 {
		return
	}
	d.lock.Lock()
	d.screenW = width
	d.screenH = height
	if d.ptrX >= width {
		d.ptrX = width - 1
	}
	if d.ptrY >= height {
		d.ptrY = height - 1
	}
	d.lock.Unlock()
}

// Modifiers returns the current Shift/Ctrl/Alt bitmask.
func (d *InputDevice) Modifiers() uint8 {
	if d == nil {
		return 0
	}
	d.lock.Lock()
	var m uint8
	if d.shiftL || d.shiftR {
		m |= ModShift
	}
	if d.ctrlL || d.ctrlR {
		m |= ModCtrl
	}
	if d.altL || d.altR {
		m |= ModAlt
	}
	d.lock.Unlock()
	return m
}

// PointerState returns the latest pointer coordinates and button mask.
func (d *InputDevice) PointerState() PointerData {
	if d == nil {
		return PointerData{X: 395, Y: 268}
	}
	d.lock.Lock()
	out := PointerData{
		X:       d.ptrX,
		Y:       d.ptrY,
		Buttons: d.ptrButtons,
		Present: d.ptr != nil,
	}
	d.lock.Unlock()
	return out
}

func scaleAbs(val, minV, maxV uint32, screenDim int) int {
	if screenDim <= 1 {
		return 0
	}
	span := int64(maxV) - int64(minV)
	if span <= 0 {
		span = 32767
	}
	v := int64(val) - int64(minV)
	if v < 0 {
		v = 0
	}
	if v > span {
		v = span
	}
	return int((v * int64(screenDim-1)) / span)
}

// PollPointer drains pending VirtIO tablet/mouse events from the pointer used ring.
// Returns updated PointerData and true if position, buttons, or wheel changed.
// Stops at EV_SYN after a button transition so rapid press+release clicks are never coalesced away.
func (d *InputDevice) PollPointer() (PointerData, bool) {
	if d == nil || d.ptr == nil {
		return d.PointerState(), false
	}

	d.lock.Lock()
	defer d.lock.Unlock()

	sub := d.ptr
	q := sub.queue
	changed := false
	var pressed uint8
	var released uint8
	wheel := 0
	hadBtnEdge := false

	for drained := 0; drained < maxInputDrain && q.LastUsedIdx != q.UsedIdxVolatile(); drained++ {
		elem := q.Used.Ring[q.LastUsedIdx%q.Size]
		descIdx := uint16(elem.ID)
		q.LastUsedIdx++
		if descIdx >= q.Size {
			continue
		}
		ev := sub.events[descIdx]

		// Recycle descriptor back to QEMU immediately.
		q.PushAvail(descIdx)
		sub.trans.AckInterrupt()

		switch ev.Type {
		case evAbs:
			switch ev.Code {
			case absX:
				nx := scaleAbs(ev.Value, d.absMinX, d.absMaxX, d.screenW)
				if nx != d.ptrX {
					d.ptrX = nx
					changed = true
				}
			case absY:
				ny := scaleAbs(ev.Value, d.absMinY, d.absMaxY, d.screenH)
				if ny != d.ptrY {
					d.ptrY = ny
					changed = true
				}
			}
		case evRel:
			delta := int(int32(ev.Value))
			switch ev.Code {
			case relX:
				nx := d.ptrX + delta
				if nx < 0 {
					nx = 0
				} else if nx >= d.screenW {
					nx = d.screenW - 1
				}
				if nx != d.ptrX {
					d.ptrX = nx
					changed = true
				}
			case relY:
				ny := d.ptrY + delta
				if ny < 0 {
					ny = 0
				} else if ny >= d.screenH {
					ny = d.screenH - 1
				}
				if ny != d.ptrY {
					d.ptrY = ny
					changed = true
				}
			case relWheel:
				if delta != 0 {
					wheel += delta
					changed = true
				}
			}
		case evKey:
			var mask uint8
			switch ev.Code {
			case btnLeft:
				mask = BtnLeft
			case btnRight:
				mask = BtnRight
			case btnMiddle:
				mask = BtnMiddle
			}
			if mask != 0 {
				if ev.Value != 0 {
					if d.ptrButtons&mask == 0 {
						d.ptrButtons |= mask
						pressed |= mask
						hadBtnEdge = true
						changed = true
					}
				} else {
					if d.ptrButtons&mask != 0 {
						d.ptrButtons &^= mask
						released |= mask
						hadBtnEdge = true
						changed = true
					}
				}
			}
		case evSyn:
			if hadBtnEdge {
				return PointerData{
					X:        d.ptrX,
					Y:        d.ptrY,
					Buttons:  d.ptrButtons,
					Pressed:  pressed,
					Released: released,
					Wheel:    wheel,
					Present:  true,
				}, true
			}
		}
	}

	return PointerData{
		X:        d.ptrX,
		Y:        d.ptrY,
		Buttons:  d.ptrButtons,
		Pressed:  pressed,
		Released: released,
		Wheel:    wheel,
		Present:  true,
	}, changed
}

// TryReadKey polls the VirtIO keyboard used ring for the next key press.
// Returns (key, true) for printable ASCII, Ctrl+letter (0x01..0x1A), or special keys.
func (d *InputDevice) TryReadKey() (int, bool) {
	if d == nil || d.kbd == nil {
		return KeyNone, false
	}
	d.lock.Lock()
	defer d.lock.Unlock()

	sub := d.kbd
	q := sub.queue
	for drained := 0; drained < maxInputDrain && q.LastUsedIdx != q.UsedIdxVolatile(); drained++ {
		elem := q.Used.Ring[q.LastUsedIdx%q.Size]
		descIdx := uint16(elem.ID)
		q.LastUsedIdx++
		if descIdx >= q.Size {
			continue
		}
		ev := sub.events[descIdx]

		// Recycle descriptor back to QEMU immediately.
		q.PushAvail(descIdx)
		sub.trans.AckInterrupt()

		if ev.Type != evKey {
			continue
		}
		// Track modifier key states.
		switch ev.Code {
		case 42: // KEY_LEFTSHIFT
			d.shiftL = ev.Value != 0
			continue
		case 54: // KEY_RIGHTSHIFT
			d.shiftR = ev.Value != 0
			continue
		case 29: // KEY_LEFTCTRL
			d.ctrlL = ev.Value != 0
			continue
		case 97: // KEY_RIGHTCTRL
			d.ctrlR = ev.Value != 0
			continue
		case 56: // KEY_LEFTALT
			d.altL = ev.Value != 0
			continue
		case 100: // KEY_RIGHTALT
			d.altR = ev.Value != 0
			continue
		}
		// Only report key-down (1) and key-repeat (2).
		if ev.Value == 0 {
			continue
		}
		shift := d.shiftL || d.shiftR
		ctrl := d.ctrlL || d.ctrlR
		if k := translateEvdev(ev.Code, shift, ctrl); k != KeyNone {
			return k, true
		}
	}
	return KeyNone, false
}

func translateEvdev(code uint16, shift, ctrl bool) int {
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
	case 102:
		return KeyHome
	case 103:
		return KeyUp
	case 104:
		return KeyPageUp
	case 105:
		return KeyLeft
	case 106:
		return KeyRight
	case 107:
		return KeyEnd
	case 108:
		return KeyDown
	case 109:
		return KeyPageDown
	case 111:
		return KeyDelete
	}

	var ch byte
	// Row 1: 1..0
	const row1 = "1234567890-="
	const row1S = "!@#$%^&*()_+"
	if code >= 2 && code <= 13 {
		if shift {
			ch = row1S[code-2]
		} else {
			ch = row1[code-2]
		}
	}
	// QWERTY row
	const row2 = "qwertyuiop[]"
	const row2S = "QWERTYUIOP{}"
	if code >= 16 && code <= 27 {
		if shift {
			ch = row2S[code-16]
		} else {
			ch = row2[code-16]
		}
	}
	// ASDF row
	const row3 = "asdfghjkl;'`"
	const row3S = "ASDFGHJKL:\"~"
	if code >= 30 && code <= 41 {
		if shift {
			ch = row3S[code-30]
		} else {
			ch = row3[code-30]
		}
	}
	// ZXCV row
	const row4 = "\\zxcvbnm,./"
	const row4S = "|ZXCVBNM<>?"
	if code >= 43 && code <= 53 {
		if shift {
			ch = row4S[code-43]
		} else {
			ch = row4[code-43]
		}
	}
	if ch == 0 {
		return KeyNone
	}
	if ctrl {
		if ch >= 'a' && ch <= 'z' {
			return int(ch - 'a' + 1)
		}
		if ch >= 'A' && ch <= 'Z' {
			return int(ch - 'A' + 1)
		}
	}
	return int(ch)
}
