// Package fb implements a bare-metal QEMU `ramfb` framebuffer driver using
// QEMU's MMIO Firmware Configuration (`fw_cfg`) DMA interface on AArch64 `virt`.
package fb

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const (
	// QEMU `virt` fw_cfg MMIO base address.
	fwCfgBase     uintptr = 0x09020000
	fwCfgRegData  uintptr = 0x00
	fwCfgRegSel   uintptr = 0x08
	fwCfgRegDMA   uintptr = 0x10

	// fw_cfg selectors.
	fwCfgSig     uint16 = 0x0000
	fwCfgID      uint16 = 0x0001
	fwCfgFileDir uint16 = 0x0019

	// fw_cfg DMA control flags.
	dmaError  uint32 = 1 << 0
	dmaRead   uint32 = 1 << 1
	dmaSkip   uint32 = 1 << 2
	dmaSelect uint32 = 1 << 3
	dmaWrite  uint32 = 1 << 4

	// DRM_FORMAT_XRGB8888 = fourcc('X','R','2','4') = 0x34325258.
	drmFormatXRGB8888 uint32 = 0x34325258

	DefaultWidth  = 800
	DefaultHeight = 600
)

// Framebuffer holds an active 32-bit XRGB8888 linear framebuffer (front + back buffer).
type Framebuffer struct {
	Width       int
	Height      int
	StrideBytes int
	FrontAddr   uintptr
	BackAddr    uintptr
	Front       []uint32
	Back        []uint32
}

type fwCfgDMAAccess struct {
	Control uint32 // big-endian
	Length  uint32 // big-endian
	Address uint64 // big-endian
}

func bswap16(v uint16) uint16 {
	return (v >> 8) | (v << 8)
}

func bswap32(v uint32) uint32 {
	return ((v & 0x000000FF) << 24) |
		((v & 0x0000FF00) << 8) |
		((v & 0x00FF0000) >> 8) |
		((v & 0xFF000000) >> 24)
}

func bswap64(v uint64) uint64 {
	return (uint64(bswap32(uint32(v))) << 32) | uint64(bswap32(uint32(v>>32)))
}

func fwCfgDMA(dmaPage uintptr, control uint32, length uint32, bufAddr uintptr) bool {
	access := (*fwCfgDMAAccess)(unsafe.Pointer(dmaPage))
	access.Control = bswap32(control)
	access.Length = bswap32(length)
	access.Address = bswap64(uint64(bufAddr))
	psci.DSB()

	// Write big-endian physical address of access struct to fw_cfg DMA register (64-bit).
	dmaReg := (*volatile.Register64)(unsafe.Pointer(fwCfgBase + fwCfgRegDMA))
	dmaReg.Set(bswap64(uint64(dmaPage)))
	psci.DSB()

	// Wait for QEMU to clear the control register.
	ctrlReg := (*volatile.Register32)(unsafe.Pointer(&access.Control))
	for i := 0; i < 10_000_000; i++ {
		c := bswap32(ctrlReg.Get())
		if c == 0 {
			psci.DSB()
			return true
		}
		if c&dmaError != 0 {
			return false
		}
	}
	return false
}

// Init probes QEMU `fw_cfg` for `etc/ramfb`, allocates a double-buffered
// width x height 32-bit XRGB8888 framebuffer from the PMM, and activates it.
func Init(width, height int) (*Framebuffer, bool) {
	if width <= 0 || height <= 0 {
		width, height = DefaultWidth, DefaultHeight
	}

	// Allocate 2 scratch pages for fw_cfg DMA descriptor + directory listing.
	dmaPage, ok := mm.AllocPages(2)
	if !ok {
		return nil, false
	}
	defer mm.FreePages(dmaPage, 2)

	// Verify fw_cfg signature ("QEMU").
	sigBuf := dmaPage + 64
	if !fwCfgDMA(dmaPage, (uint32(fwCfgSig)<<16)|dmaSelect|dmaRead, 4, sigBuf) {
		return nil, false
	}
	sig := (*[4]byte)(unsafe.Pointer(sigBuf))
	if sig[0] != 'Q' || sig[1] != 'E' || sig[2] != 'M' || sig[3] != 'U' {
		return nil, false
	}

	// Read file directory count (4-byte big-endian).
	countBuf := dmaPage + 64
	if !fwCfgDMA(dmaPage, (uint32(fwCfgFileDir)<<16)|dmaSelect|dmaRead, 4, countBuf) {
		return nil, false
	}
	count := bswap32(*(*uint32)(unsafe.Pointer(countBuf)))
	if count == 0 || count > 96 {
		return nil, false
	}

	// Read directory entries (64 bytes each) into second scratch page.
	dirBuf := dmaPage + 128
	dirBytes := count * 64
	if !fwCfgDMA(dmaPage, dmaRead, dirBytes, dirBuf) {
		return nil, false
	}

	var ramfbSel uint16
	found := false
	for i := uint32(0); i < count; i++ {
		entryAddr := dirBuf + uintptr(i*64)
		raw := (*[64]byte)(unsafe.Pointer(entryAddr))
		sel := (uint16(raw[4]) << 8) | uint16(raw[5])
		nameLen := 0
		for nameLen < 56 && raw[8+nameLen] != 0 {
			nameLen++
		}
		if string(raw[8:8+nameLen]) == "etc/ramfb" {
			ramfbSel = sel
			found = true
			break
		}
	}
	if !found {
		return nil, false
	}

	// Allocate front and back buffers from PMM.
	pixelCount := width * height
	fbBytes := uintptr(pixelCount * 4)
	pagesNeeded := int((fbBytes + mm.PageSize - 1) / mm.PageSize)

	frontAddr, ok1 := mm.AllocPages(pagesNeeded)
	backAddr, ok2 := mm.AllocPages(pagesNeeded)
	if !ok1 || !ok2 {
		if ok1 {
			mm.FreePages(frontAddr, pagesNeeded)
		}
		if ok2 {
			mm.FreePages(backAddr, pagesNeeded)
		}
		return nil, false
	}

	// Build 28-byte big-endian RAMFBCfg struct and write it to `etc/ramfb`.
	cfgAddr := dmaPage + 64
	cfg := (*[28]byte)(unsafe.Pointer(cfgAddr))
	putBE64(cfg[0:8], uint64(frontAddr))
	putBE32(cfg[8:12], drmFormatXRGB8888)
	putBE32(cfg[12:16], 0)
	putBE32(cfg[16:20], uint32(width))
	putBE32(cfg[20:24], uint32(height))
	putBE32(cfg[24:28], uint32(width*4))

	if !fwCfgDMA(dmaPage, (uint32(ramfbSel)<<16)|dmaSelect|dmaWrite, 28, cfgAddr) {
		mm.FreePages(frontAddr, pagesNeeded)
		mm.FreePages(backAddr, pagesNeeded)
		return nil, false
	}

	frontSlice := unsafe.Slice((*uint32)(unsafe.Pointer(frontAddr)), pixelCount)
	backSlice := unsafe.Slice((*uint32)(unsafe.Pointer(backAddr)), pixelCount)

	return &Framebuffer{
		Width:       width,
		Height:      height,
		StrideBytes: width * 4,
		FrontAddr:   frontAddr,
		BackAddr:    backAddr,
		Front:       frontSlice,
		Back:        backSlice,
	}, true
}

// Present copies the back buffer to the live scanout front buffer atomically.
func (f *Framebuffer) Present() {
	copy(f.Front, f.Back)
	psci.DSB()
}

// PresentRect copies a clamped rectangular sub-region from the back buffer
// to the live scanout front buffer for dirty-rect compositing.
func (f *Framebuffer) PresentRect(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > f.Width {
		x1 = f.Width
	}
	if y1 > f.Height {
		y1 = f.Height
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}
	if x0 == 0 && x1 == f.Width {
		copy(f.Front[y0*f.Width:y1*f.Width], f.Back[y0*f.Width:y1*f.Width])
	} else {
		for py := y0; py < y1; py++ {
			row := py * f.Width
			copy(f.Front[row+x0:row+x1], f.Back[row+x0:row+x1])
		}
	}
	psci.DSB()
}

// Checksum returns a simple hash & non-black pixel count of the live front buffer
// for automated graphical rendering verification tests.
func (f *Framebuffer) Checksum() (hash uint64, nonBlack int) {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(f.Front); i += 7 {
		p := f.Front[i] & 0x00FFFFFF
		if p != 0 {
			nonBlack++
		}
		h ^= uint64(p)
		h *= 1099511628211
	}
	return h, nonBlack
}

func putBE32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func putBE64(b []byte, v uint64) {
	putBE32(b[0:4], uint32(v>>32))
	putBE32(b[4:8], uint32(v))
}
