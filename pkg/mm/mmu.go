package mm

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

//export enableMMU
func enableMMU(ttbr0, mair, tcr uint64)

//export flushTLB
func flushTLB()

//export readSCTLR
func readSCTLR() uint64

//export flushICache
func flushICache()

const (
	// Descriptor types (bits [1:0]).
	descInvalid uint64 = 0b00
	descBlock   uint64 = 0b01 // L1 (1 GiB) or L2 (2 MiB) block
	descTable   uint64 = 0b11 // L1 -> L2 or L2 -> L3 table pointer
	descPage    uint64 = 0b11 // L3 (4 KiB) page descriptor

	// Descriptor attribute flags.
	attrAF       uint64 = 1 << 10 // Access Flag (must be 1)
	attrSHInner  uint64 = 3 << 8  // Inner Shareable
	attrAPEL1RW  uint64 = 0 << 6  // EL1 Read/Write, EL0 No Access
	attrAPUserRW uint64 = 1 << 6  // EL1 Read/Write, EL0 Read/Write
	attrAPEL1RO  uint64 = 2 << 6  // EL1 Read-Only, EL0 No Access
	attrAPUserRO uint64 = 3 << 6  // EL1 Read-Only, EL0 Read-Only
	attrPXN      uint64 = 1 << 53 // Privileged Execute Never
	attrUXN      uint64 = 1 << 54 // Unprivileged Execute Never

	// MAIR_EL1 attribute indices (bits [4:2]).
	mairIdxDevice   uint64 = 0 << 2 // Attr0 = 0x00 (Device-nGnRnE)
	mairIdxNormalWB uint64 = 1 << 2 // Attr1 = 0xFF (Normal Write-Back WA)
	mairIdxNormalNC uint64 = 2 << 2 // Attr2 = 0x44 (Normal Non-Cacheable)

	// MAIR_EL1 value encoding Attr0=0x00, Attr1=0xFF, Attr2=0x44.
	mairValue uint64 = (0x00 << 0) | (0xFF << 8) | (0x44 << 16)

	// TCR_EL1 for 39-bit VA (T0SZ=25), 4 KiB granule (TG0=0), WB-WA, Inner Shareable,
	// EPD1=1 (TTBR1 disabled), IPS=40-bit PA (0b010).
	tcrValue uint64 = (25 << 0) |
		(1 << 8) | // IRGN0: WB-WA
		(1 << 10) | // ORGN0: WB-WA
		(3 << 12) | // SH0: Inner Shareable
		(0 << 14) | // TG0: 4 KiB
		(1 << 23) | // EPD1: disable TTBR1
		(2 << 32) // IPS: 40-bit PA (1 TiB)

	// Public flag combinations for MapPage4K.
	FlagsDeviceRW   uint64 = attrAF | attrAPEL1RW | mairIdxDevice | attrPXN | attrUXN
	FlagsNormalRWX  uint64 = attrAF | attrSHInner | attrAPEL1RW | mairIdxNormalWB
	FlagsNormalRW   uint64 = attrAF | attrSHInner | attrAPEL1RW | mairIdxNormalWB | attrPXN | attrUXN
	FlagsNormalRO   uint64 = attrAF | attrSHInner | attrAPEL1RO | mairIdxNormalWB | attrPXN | attrUXN
	FlagsNormalNCRW uint64 = attrAF | attrSHInner | attrAPEL1RW | mairIdxNormalNC | attrPXN | attrUXN
	FlagsUserRX     uint64 = attrAF | attrSHInner | attrAPUserRW | mairIdxNormalWB | attrPXN
	FlagsUserRW     uint64 = attrAF | attrSHInner | attrAPUserRW | mairIdxNormalWB | attrPXN | attrUXN

	blockSize2M uintptr = 2 * 1024 * 1024
)

type pageTable [512]uint64

var (
	l1TableAddr uintptr
	mmuActive   bool
)

// InitMMU builds a 3-level AArch64 page table (39-bit VA, 4 KiB granule)
// identity-mapping QEMU `virt` MMIO as Device-nGnRnE and RAM as Normal WB-WA,
// leaving 0x0000_0000..0x001F_FFFF unmapped as a null-pointer guard, then enables
// the MMU and instruction/data caches in SCTLR_EL1.
func InitMMU(ramStart, ramEnd uintptr) bool {
	l1Phys, ok := AllocPage()
	if !ok {
		return false
	}
	l2MMIO, ok := AllocPage()
	if !ok {
		return false
	}
	l2RAM, ok := AllocPage()
	if !ok {
		return false
	}

	l1 := (*pageTable)(unsafe.Pointer(l1Phys))
	mmioTbl := (*pageTable)(unsafe.Pointer(l2MMIO))
	ramTbl := (*pageTable)(unsafe.Pointer(l2RAM))

	// L1[0] covers 0x0000_0000 .. 0x3FFF_FFFF (1 GiB): point to L2 MMIO table.
	l1[0] = uint64(l2MMIO) | descTable
	// Map 2 MiB blocks from 0x0020_0000 .. 0x3FFF_FFFF as Device-nGnRnE.
	// Entry 0 (0x0000_0000..0x001F_FFFF) is intentionally left invalid (NULL guard!).
	for i := uintptr(1); i < 512; i++ {
		pa := i * blockSize2M
		mmioTbl[i] = uint64(pa) | FlagsDeviceRW | descBlock
	}

	// L1[1] covers 0x4000_0000 .. 0x7FFF_FFFF (1 GiB): point to L2 RAM table.
	l1[1] = uint64(l2RAM) | descTable
	ramBlocks := (ramEnd - ramStart + blockSize2M - 1) / blockSize2M
	for i := uintptr(0); i < ramBlocks && i < 512; i++ {
		pa := ramStart + i*blockSize2M
		ramTbl[i] = uint64(pa) | FlagsNormalRWX | descBlock
	}

	l1TableAddr = l1Phys
	psci.DSB()
	enableMMU(uint64(l1Phys), mairValue, tcrValue)
	mmuActive = true
	return true
}

// MMUEnabled reports whether SCTLR_EL1.M is currently enabled.
func MMUEnabled() bool {
	return mmuActive && (readSCTLR()&1) != 0
}

// RootTableAddr returns the physical address loaded into TTBR0_EL1.
func RootTableAddr() uintptr {
	return l1TableAddr
}

// MAIRValue returns the MAIR_EL1 configuration used by GoOS (for SMP bring-up).
func MAIRValue() uint64 { return mairValue }

// TCRValue returns the TCR_EL1 configuration used by GoOS (for SMP bring-up).
func TCRValue() uint64 { return tcrValue }

// MapPage4K maps a single 4 KiB virtual address va to physical address pa
// with the given AArch64 page attributes, allocating intermediate L2/L3 tables
// from the PMM on demand.
func MapPage4K(va, pa uintptr, flags uint64) bool {
	if l1TableAddr == 0 {
		return false
	}
	va &= ^(PageSize - 1)
	pa &= ^(PageSize - 1)

	l1Idx := (va >> 30) & 0x1FF
	l2Idx := (va >> 21) & 0x1FF
	l3Idx := (va >> 12) & 0x1FF

	l1 := (*pageTable)(unsafe.Pointer(l1TableAddr))
	var l2 *pageTable
	if l1[l1Idx]&0x3 != descTable {
		l2Phys, ok := AllocPage()
		if !ok {
			return false
		}
		l1[l1Idx] = uint64(l2Phys) | descTable
		l2 = (*pageTable)(unsafe.Pointer(l2Phys))
	} else {
		l2 = (*pageTable)(unsafe.Pointer(uintptr(l1[l1Idx] & 0x0000FFFFFFFFF000)))
	}

	var l3 *pageTable
	if l2[l2Idx]&0x3 != descTable {
		l3Phys, ok := AllocPage()
		if !ok {
			return false
		}
		// If replacing an existing 2 MiB block, split it into 512 4 KiB pages first.
		if l2[l2Idx]&0x3 == descBlock {
			oldBase := l2[l2Idx] & 0x0000FFFFFFE00000
			oldFlags := l2[l2Idx] & ^uint64(0x0000FFFFFFE00003)
			splitTbl := (*pageTable)(unsafe.Pointer(l3Phys))
			for i := uint64(0); i < 512; i++ {
				splitTbl[i] = (oldBase + i*uint64(PageSize)) | oldFlags | descPage
			}
		}
		l2[l2Idx] = uint64(l3Phys) | descTable
		l3 = (*pageTable)(unsafe.Pointer(l3Phys))
	} else {
		l3 = (*pageTable)(unsafe.Pointer(uintptr(l2[l2Idx] & 0x0000FFFFFFFFF000)))
	}

	l3[l3Idx] = uint64(pa) | flags | descPage
	if mmuActive {
		flushTLB()
	}
	return true
}

// UnmapPage4K clears a 4 KiB L3 page mapping and flushes the TLB.
func UnmapPage4K(va uintptr) {
	if l1TableAddr == 0 {
		return
	}
	l1Idx := (va >> 30) & 0x1FF
	l2Idx := (va >> 21) & 0x1FF
	l3Idx := (va >> 12) & 0x1FF

	l1 := (*pageTable)(unsafe.Pointer(l1TableAddr))
	if l1[l1Idx]&0x3 != descTable {
		return
	}
	l2 := (*pageTable)(unsafe.Pointer(uintptr(l1[l1Idx] & 0x0000FFFFFFFFF000)))
	if l2[l2Idx]&0x3 != descTable {
		return
	}
	l3 := (*pageTable)(unsafe.Pointer(uintptr(l2[l2Idx] & 0x0000FFFFFFFFF000)))
	l3[l3Idx] = descInvalid
	if mmuActive {
		flushTLB()
	}
}

// SyncICache invalidates instruction cache lines after writing newly loaded code.
func SyncICache() {
	flushICache()
}

// Translate walks the active page tables in software to resolve va -> pa.
func Translate(va uintptr) (uintptr, bool) {
	if l1TableAddr == 0 {
		return 0, false
	}
	l1Idx := (va >> 30) & 0x1FF
	l2Idx := (va >> 21) & 0x1FF
	l3Idx := (va >> 12) & 0x1FF

	l1 := (*pageTable)(unsafe.Pointer(l1TableAddr))
	e1 := l1[l1Idx]
	if e1&0x1 == 0 {
		return 0, false
	}
	if e1&0x3 == descBlock {
		return uintptr(e1&0x0000FFFFC0000000) | (va & 0x3FFFFFFF), true
	}

	l2 := (*pageTable)(unsafe.Pointer(uintptr(e1 & 0x0000FFFFFFFFF000)))
	e2 := l2[l2Idx]
	if e2&0x1 == 0 {
		return 0, false
	}
	if e2&0x3 == descBlock {
		return uintptr(e2&0x0000FFFFFFE00000) | (va & 0x1FFFFF), true
	}

	l3 := (*pageTable)(unsafe.Pointer(uintptr(e2 & 0x0000FFFFFFFFF000)))
	e3 := l3[l3Idx]
	if e3&0x3 != descPage {
		return 0, false
	}
	return uintptr(e3&0x0000FFFFFFFFF000) | (va & 0xFFF), true
}
