package mm

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

//export enableMMU
func enableMMU(ttbr0, mair, tcr uint64)

//export switchTTBR0
func switchTTBR0(ttbr0 uint64)

//export cpuDSBIshSt
func cpuDSBIshSt()

//export flushTLB
func flushTLB()

//export readSCTLR
func readSCTLR() uint64

//export cleanDCacheRange
func cleanDCacheRange(addr, size uintptr)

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

	// Public AP inspection masks for TranslateIn.
	AttrAPUserBit uint64 = 1 << 6 // AP[1] = 1: accessible from EL0
	AttrAPROBit   uint64 = 1 << 7 // AP[2] = 1: read-only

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

	// Public flag combinations for MapPage4K / MapPage4KIn.
	FlagsDeviceRW   uint64 = attrAF | attrAPEL1RW | mairIdxDevice | attrPXN | attrUXN
	FlagsNormalRWX  uint64 = attrAF | attrSHInner | attrAPEL1RW | mairIdxNormalWB
	FlagsNormalRW   uint64 = attrAF | attrSHInner | attrAPEL1RW | mairIdxNormalWB | attrPXN | attrUXN
	FlagsNormalRO   uint64 = attrAF | attrSHInner | attrAPEL1RO | mairIdxNormalWB | attrPXN | attrUXN
	FlagsNormalNCRW uint64 = attrAF | attrSHInner | attrAPEL1RW | mairIdxNormalNC | attrPXN | attrUXN
	// EL0 W^X enforced: executable code is EL0 Read-Only (attrAPUserRO) and PXN.
	FlagsUserRX uint64 = attrAF | attrSHInner | attrAPUserRO | mairIdxNormalWB | attrPXN
	FlagsUserRO uint64 = attrAF | attrSHInner | attrAPUserRO | mairIdxNormalWB | attrPXN | attrUXN
	FlagsUserRW uint64 = attrAF | attrSHInner | attrAPUserRW | mairIdxNormalWB | attrPXN | attrUXN

	blockSize2M uintptr = 2 * 1024 * 1024
)

type pageTable [512]uint64

var (
	l1TableAddr uintptr
	mmuActive   bool
	mmuLock     uint32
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
	// Entry 0 (0x0000_0000..0x001F_FFFF) is intentionally left invalid (NULL guard!).
	for i := uintptr(1); i < 512; i++ {
		pa := i * blockSize2M
		mmioTbl[i] = uint64(pa) | FlagsDeviceRW | descBlock
	}

	// L1[1] covers 0x4000_0000 .. 0x7FFF_FFFF (1 GiB): point to L2 RAM table.
	ramBlocks := (ramEnd - ramStart + blockSize2M - 1) / blockSize2M
	for i := uintptr(0); i < ramBlocks && i < 512; i++ {
		pa := ramStart + i*blockSize2M
		ramTbl[i] = uint64(pa) | FlagsNormalRWX | descBlock
	}

	cpuDSBIshSt()
	l1[0] = uint64(l2MMIO) | descTable
	l1[1] = uint64(l2RAM) | descTable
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

// RootTableAddr returns the physical address of the kernel's root L1 page table.
func RootTableAddr() uintptr {
	return l1TableAddr
}

// MAIRValue returns the MAIR_EL1 configuration used by GoOS (for SMP bring-up).
func MAIRValue() uint64 { return mairValue }

// TCRValue returns the TCR_EL1 configuration used by GoOS (for SMP bring-up).
func TCRValue() uint64 { return tcrValue }

// SwitchTTBR0 loads a page table root into TTBR0_EL1 and invalidates local TLB entries.
func SwitchTTBR0(rootL1 uintptr) {
	if rootL1 == 0 {
		rootL1 = l1TableAddr
	}
	if rootL1 == 0 || !mmuActive {
		return
	}
	switchTTBR0(uint64(rootL1))
}

// NewUserPageTable allocates an isolated L1 page table for an EL0 user process.
// Kernel MMIO (L1[0]) and Kernel RAM (L1[1]) entries are cloned with EL1-only
// permissions while L1[2..511] start completely empty for private user mappings.
func NewUserPageTable() (uintptr, bool) {
	if l1TableAddr == 0 {
		return 0, false
	}
	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&mmuLock)

	userL1Phys, ok := AllocPage()
	if !ok {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, false
	}

	kernL1 := (*pageTable)(unsafe.Pointer(l1TableAddr))
	userL1 := (*pageTable)(unsafe.Pointer(userL1Phys))
	userL1[0] = kernL1[0]
	userL1[1] = kernL1[1]
	cpuDSBIshSt()

	RawSpinUnlock(&mmuLock)
	psci.RestoreIRQs(state)
	return userL1Phys, true
}

// DestroyUserPageTable frees all user physical data pages and intermediate L2/L3
// page tables under L1[2..511] of rootL1, then frees rootL1 itself and flushes TLB.
// The caller must have switched TTBR0_EL1 away from rootL1 before calling this.
func DestroyUserPageTable(rootL1 uintptr) {
	if rootL1 == 0 || rootL1 == l1TableAddr {
		return
	}

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&mmuLock)

	l1 := (*pageTable)(unsafe.Pointer(rootL1))
	for l1Idx := 2; l1Idx < 512; l1Idx++ {
		e1 := l1[l1Idx]
		if e1&0x3 != descTable {
			continue
		}
		l2Phys := uintptr(e1 & 0x0000FFFFFFFFF000)
		l2 := (*pageTable)(unsafe.Pointer(l2Phys))
		for l2Idx := 0; l2Idx < 512; l2Idx++ {
			e2 := l2[l2Idx]
			if e2&0x3 != descTable {
				continue
			}
			l3Phys := uintptr(e2 & 0x0000FFFFFFFFF000)
			l3 := (*pageTable)(unsafe.Pointer(l3Phys))
			for l3Idx := 0; l3Idx < 512; l3Idx++ {
				e3 := l3[l3Idx]
				if e3&0x3 == descPage {
					dataPA := uintptr(e3 & 0x0000FFFFFFFFF000)
					l3[l3Idx] = descInvalid
					FreePage(dataPA)
				}
			}
			l2[l2Idx] = descInvalid
			FreePage(l3Phys)
		}
		l1[l1Idx] = descInvalid
		FreePage(l2Phys)
	}
	l1[0] = descInvalid
	l1[1] = descInvalid
	FreePage(rootL1)
	if mmuActive {
		flushTLB()
	}

	RawSpinUnlock(&mmuLock)
	psci.RestoreIRQs(state)
}

// MapPage4K maps a single 4 KiB virtual address va to physical address pa in the
// kernel's root page table, allocating intermediate L2/L3 tables on demand.
func MapPage4K(va, pa uintptr, flags uint64) bool {
	return MapPage4KIn(l1TableAddr, va, pa, flags)
}

// MapPage4KIn maps a single 4 KiB virtual address va to physical address pa in
// the given L1 page table root, with IRQ-safe SMP locking and dsb ishst barriers.
func MapPage4KIn(rootL1, va, pa uintptr, flags uint64) bool {
	if rootL1 == 0 || (uint64(va)>>39) != 0 {
		return false
	}
	va &= ^(PageSize - 1)
	pa &= ^(PageSize - 1)

	l1Idx := (va >> 30) & 0x1FF
	l2Idx := (va >> 21) & 0x1FF
	l3Idx := (va >> 12) & 0x1FF

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&mmuLock)

	l1 := (*pageTable)(unsafe.Pointer(rootL1))
	var l2 *pageTable
	if l1[l1Idx]&0x3 != descTable {
		l2Phys, ok := AllocPage()
		if !ok {
			RawSpinUnlock(&mmuLock)
			psci.RestoreIRQs(state)
			return false
		}
		cpuDSBIshSt()
		l1[l1Idx] = uint64(l2Phys) | descTable
		cpuDSBIshSt()
		l2 = (*pageTable)(unsafe.Pointer(l2Phys))
	} else {
		l2 = (*pageTable)(unsafe.Pointer(uintptr(l1[l1Idx] & 0x0000FFFFFFFFF000)))
	}

	var l3 *pageTable
	if l2[l2Idx]&0x3 != descTable {
		l3Phys, ok := AllocPage()
		if !ok {
			RawSpinUnlock(&mmuLock)
			psci.RestoreIRQs(state)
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
		cpuDSBIshSt()
		l2[l2Idx] = uint64(l3Phys) | descTable
		cpuDSBIshSt()
		l3 = (*pageTable)(unsafe.Pointer(l3Phys))
	} else {
		l3 = (*pageTable)(unsafe.Pointer(uintptr(l2[l2Idx] & 0x0000FFFFFFFFF000)))
	}

	l3[l3Idx] = uint64(pa) | flags | descPage
	cpuDSBIshSt()
	if mmuActive {
		flushTLB()
	}

	RawSpinUnlock(&mmuLock)
	psci.RestoreIRQs(state)
	return true
}

// UnmapPage4K clears a 4 KiB L3 page mapping in the kernel root page table.
func UnmapPage4K(va uintptr) {
	UnmapPage4KIn(l1TableAddr, va)
}

// UnmapPage4KIn clears a 4 KiB L3 page mapping in rootL1, flushes the TLB, and
// returns the previously mapped physical page address (if any).
func UnmapPage4KIn(rootL1, va uintptr) (uintptr, bool) {
	if rootL1 == 0 || (uint64(va)>>39) != 0 {
		return 0, false
	}
	l1Idx := (va >> 30) & 0x1FF
	l2Idx := (va >> 21) & 0x1FF
	l3Idx := (va >> 12) & 0x1FF

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&mmuLock)

	l1 := (*pageTable)(unsafe.Pointer(rootL1))
	if l1[l1Idx]&0x3 != descTable {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, false
	}
	l2 := (*pageTable)(unsafe.Pointer(uintptr(l1[l1Idx] & 0x0000FFFFFFFFF000)))
	if l2[l2Idx]&0x3 != descTable {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, false
	}
	l3 := (*pageTable)(unsafe.Pointer(uintptr(l2[l2Idx] & 0x0000FFFFFFFFF000)))
	old := l3[l3Idx]
	if old&0x3 != descPage {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, false
	}
	oldPA := uintptr(old & 0x0000FFFFFFFFF000)
	l3[l3Idx] = descInvalid
	cpuDSBIshSt()
	if mmuActive {
		flushTLB()
	}

	RawSpinUnlock(&mmuLock)
	psci.RestoreIRQs(state)
	return oldPA, true
}

// CleanDCacheRange cleans the D-cache to Point of Unification (dc cvau) over [addr, addr+size).
func CleanDCacheRange(addr, size uintptr) {
	if size > 0 {
		cleanDCacheRange(addr, size)
	}
}

// SyncICache invalidates instruction cache lines after writing newly loaded code.
func SyncICache() {
	flushICache()
}

// SyncICacheRange cleans the D-cache to Point of Unification (dc cvau) over
// [addr, addr+size) and invalidates the instruction cache (ic iallu).
func SyncICacheRange(addr, size uintptr) {
	if size > 0 {
		cleanDCacheRange(addr, size)
	}
	flushICache()
}

// Translate walks the kernel page tables in software to resolve va -> pa.
func Translate(va uintptr) (uintptr, bool) {
	pa, _, ok := TranslateIn(l1TableAddr, va)
	return pa, ok
}

// TranslateIn walks the specified L1 page table in software to resolve va -> (pa, attrs).
func TranslateIn(rootL1, va uintptr) (uintptr, uint64, bool) {
	if rootL1 == 0 || (uint64(va)>>39) != 0 {
		return 0, 0, false
	}
	l1Idx := (va >> 30) & 0x1FF
	l2Idx := (va >> 21) & 0x1FF
	l3Idx := (va >> 12) & 0x1FF

	state := psci.SaveAndDisableIRQs()
	RawSpinLock(&mmuLock)

	l1 := (*pageTable)(unsafe.Pointer(rootL1))
	e1 := l1[l1Idx]
	if e1&0x1 == 0 {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, 0, false
	}
	if e1&0x3 == descBlock {
		pa := uintptr(e1&0x0000FFFFC0000000) | (va & 0x3FFFFFFF)
		attrs := e1 & ^uint64(0x0000FFFFC0000003)
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return pa, attrs, true
	}

	l2 := (*pageTable)(unsafe.Pointer(uintptr(e1 & 0x0000FFFFFFFFF000)))
	e2 := l2[l2Idx]
	if e2&0x1 == 0 {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, 0, false
	}
	if e2&0x3 == descBlock {
		pa := uintptr(e2&0x0000FFFFFFE00000) | (va & 0x1FFFFF)
		attrs := e2 & ^uint64(0x0000FFFFFFE00003)
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return pa, attrs, true
	}

	l3 := (*pageTable)(unsafe.Pointer(uintptr(e2 & 0x0000FFFFFFFFF000)))
	e3 := l3[l3Idx]
	if e3&0x3 != descPage {
		RawSpinUnlock(&mmuLock)
		psci.RestoreIRQs(state)
		return 0, 0, false
	}
	pa := uintptr(e3&0x0000FFFFFFFFF000) | (va & 0xFFF)
	attrs := e3 & ^uint64(0x0000FFFFFFFFF003)
	RawSpinUnlock(&mmuLock)
	psci.RestoreIRQs(state)
	return pa, attrs, true
}
