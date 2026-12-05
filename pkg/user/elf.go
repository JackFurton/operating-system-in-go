// Package user implements GoOS's EL0 userspace runtime: an AArch64 ELF64
// binary loader, hardware-isolated user page mapping (0x8000_0000+), SVC #0
// syscall dispatch, and EL0 fault containment.
package user

import (
	"errors"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/psci"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
)

const (
	UserBaseVA   uintptr = 0x80000000
	UserLimitVA  uintptr = 0x80200000 // 2 MiB user VA window
	UserStackTop uintptr = 0x80104000
	UserStackPgs         = 4 // 16 KiB user stack (0x80100000..0x80104000)

	// Linux AArch64-compatible syscall numbers (passed in x8).
	SysWrite  uint64 = 64
	SysExit   uint64 = 93
	SysSleep  uint64 = 101
	SysUptime uint64 = 102
	SysYield  uint64 = 124
	SysGetPID uint64 = 172

	ecSVC64 uint64 = 0x15

	emAArch64 uint16 = 183
	ptLoad    uint32 = 1
	pfExec    uint32 = 1
)

var (
	ErrBadELF    = errors.New("invalid AArch64 ELF64 binary")
	ErrBadAddr   = errors.New("ELF segment outside EL0 user address window")
	ErrNoMemory  = errors.New("out of physical pages for user process")
	ErrBusy      = errors.New("an EL0 user process is already active")
)

// RetCtx matches UserRetCtx layout in kernel/arch/aarch64/user.S.
type RetCtx struct {
	X19, X20 uint64
	X21, X22 uint64
	X23, X24 uint64
	X25, X26 uint64
	X27, X28 uint64
	FP, LR   uint64
	SP       uint64
	_pad     uint64
}

//export enterUserMode
func enterUserMode(entryVA, userSP uint64, retCtx *RetCtx) int64

//export exitUserMode
func exitUserMode(retCtx *RetCtx, exitCode int64)

type mappedPage struct {
	va uintptr
	pa uintptr
}

var (
	activeRetCtx *RetCtx
	userRunning  bool
)

// Init registers the EL0 synchronous trap handler with pkg/trap.
func Init() {
	trap.SetLowerSyncHandler(handleLowerSync)
}

// ExecELF loads an AArch64 ELF64 binary into hardware-isolated EL0 memory,
// runs it until SYS_EXIT or an EL0 fault, unmaps/frees all user pages, and
// returns its exit status (or -11 on EL0 memory fault).
func ExecELF(elf []byte) (int64, error) {
	if userRunning {
		return -1, ErrBusy
	}
	if len(elf) < 64 {
		return -1, ErrBadELF
	}
	if elf[0] != 0x7F || elf[1] != 'E' || elf[2] != 'L' || elf[3] != 'F' {
		return -1, ErrBadELF
	}
	if elf[4] != 2 || elf[5] != 1 { // 64-bit, little-endian
		return -1, ErrBadELF
	}
	if getU16(elf[18:20]) != emAArch64 {
		return -1, ErrBadELF
	}

	entry := uintptr(getU64(elf[24:32]))
	phoff := getU64(elf[32:40])
	phentsize := uint64(getU16(elf[54:56]))
	phnum := uint64(getU16(elf[56:58]))
	if entry < UserBaseVA || entry >= UserLimitVA || phentsize < 56 || phoff+phnum*phentsize > uint64(len(elf)) {
		return -1, ErrBadELF
	}

	var pages []mappedPage
	cleanup := func() {
		for _, mp := range pages {
			mm.UnmapPage4K(mp.va)
			mm.FreePage(mp.pa)
		}
	}

	findMapped := func(va uintptr) (uintptr, bool) {
		for _, mp := range pages {
			if mp.va == va {
				return mp.pa, true
			}
		}
		return 0, false
	}

	// Load PT_LOAD segments into fresh PMM pages mapped at UserBaseVA+.
	for i := uint64(0); i < phnum; i++ {
		off := phoff + i*phentsize
		pType := getU32(elf[off : off+4])
		if pType != ptLoad {
			continue
		}
		pFlags := getU32(elf[off+4 : off+8])
		pOffset := getU64(elf[off+8 : off+16])
		pVaddr := uintptr(getU64(elf[off+16 : off+24]))
		pFilesz := getU64(elf[off+32 : off+40])
		pMemsz := getU64(elf[off+40 : off+48])

		if pMemsz == 0 {
			continue
		}
		if pVaddr < UserBaseVA || pVaddr+uintptr(pMemsz) > UserLimitVA || pOffset+pFilesz > uint64(len(elf)) {
			cleanup()
			return -1, ErrBadAddr
		}

		mmuFlags := mm.FlagsUserRW
		if pFlags&pfExec != 0 {
			mmuFlags = mm.FlagsUserRX
		}

		pageStart := pVaddr &^ (mm.PageSize - 1)
		pageEnd := (pVaddr + uintptr(pMemsz) + mm.PageSize - 1) &^ (mm.PageSize - 1)

		for va := pageStart; va < pageEnd; va += mm.PageSize {
			pa, exists := findMapped(va)
			if !exists {
				var ok bool
				pa, ok = mm.AllocPage()
				if !ok {
					cleanup()
					return -1, ErrNoMemory
				}
				if !mm.MapPage4K(va, pa, mmuFlags) {
					mm.FreePage(pa)
					cleanup()
					return -1, ErrNoMemory
				}
				pages = append(pages, mappedPage{va: va, pa: pa})
			} else if pFlags&pfExec != 0 {
				mm.MapPage4K(va, pa, mmuFlags)
			}

			// Copy segment file bytes overlapping this page into physical RAM.
			segStart := pVaddr
			segFileEnd := pVaddr + uintptr(pFilesz)
			copyLo := va
			if segStart > copyLo {
				copyLo = segStart
			}
			copyHi := va + mm.PageSize
			if segFileEnd < copyHi {
				copyHi = segFileEnd
			}
			if copyHi > copyLo {
				dstOff := copyLo - va
				srcOff := uintptr(pOffset) + (copyLo - segStart)
				n := copyHi - copyLo
				dstSlice := unsafe.Slice((*byte)(unsafe.Pointer(pa+dstOff)), n)
				copy(dstSlice, elf[srcOff:srcOff+n])
			}
		}
	}

	// Map 16 KiB non-executable user stack (W^X).
	stackBase := UserStackTop - uintptr(UserStackPgs)*mm.PageSize
	for i := 0; i < UserStackPgs; i++ {
		va := stackBase + uintptr(i)*mm.PageSize
		pa, ok := mm.AllocPage()
		if !ok {
			cleanup()
			return -1, ErrNoMemory
		}
		if !mm.MapPage4K(va, pa, mm.FlagsUserRW) {
			mm.FreePage(pa)
			cleanup()
			return -1, ErrNoMemory
		}
		pages = append(pages, mappedPage{va: va, pa: pa})
	}

	// Ensure newly loaded user instructions are visible to the I-cache.
	mm.SyncICache()

	var retCtx RetCtx
	activeRetCtx = &retCtx
	userRunning = true

	exitCode := enterUserMode(uint64(entry), uint64(UserStackTop), &retCtx)

	userRunning = false
	activeRetCtx = nil
	cleanup()
	return exitCode, nil
}

func handleLowerSync(frame *trap.TrapFrame, esr uint64, far uint64) {
	ec := (esr >> 26) & 0x3F
	if ec != ecSVC64 {
		// Unprivileged EL0 fault (for example, touching kernel RAM): isolate and kill user process only.
		kfmt.Printf("[el0-fault] Killed user process: EC=0x%02x (%s) ELR=%p FAR=%p\n",
			ec, trap.DecodeEC(ec), frame.ELR, far)
		if activeRetCtx != nil {
			exitUserMode(activeRetCtx, -11)
		}
		return
	}

	sysNum := frame.X[8]
	switch sysNum {
	case SysWrite:
		fd := frame.X[0]
		bufVA := uintptr(frame.X[1])
		length := uintptr(frame.X[2])
		if (fd != 1 && fd != 2) || length > 4096 || bufVA < UserBaseVA || bufVA+length > UserLimitVA {
			frame.X[0] = ^uint64(0) // -1 (EFAULT/EBADF)
			return
		}
		// Copy bytes safely via verified user virtual addresses.
		s := unsafe.Slice((*byte)(unsafe.Pointer(bufVA)), length)
		for _, b := range s {
			kfmt.Printf("%c", b)
		}
		frame.X[0] = uint64(length)

	case SysExit:
		code := int64(frame.X[0])
		if activeRetCtx != nil {
			exitUserMode(activeRetCtx, code)
		}

	case SysGetPID:
		frame.X[0] = uint64(sched.CurrentID())

	case SysUptime:
		frame.X[0] = timer.UptimeMs()

	case SysYield:
		psci.EnableIRQs()
		sched.Yield()
		psci.DisableIRQs()
		frame.X[0] = 0

	case SysSleep:
		ms := frame.X[0]
		if ms > 5000 {
			ms = 5000
		}
		psci.EnableIRQs()
		sched.SleepMs(ms)
		psci.DisableIRQs()
		frame.X[0] = 0

	default:
		kfmt.Printf("[el0-syscall] Unknown syscall #%u from ELR=%p\n", sysNum, frame.ELR)
		frame.X[0] = ^uint64(0)
	}
}

func getU16(b []byte) uint16 {
	return uint16(b[0]) | uint16(b[1])<<8
}

func getU32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func getU64(b []byte) uint64 {
	return uint64(getU32(b[0:4])) | uint64(getU32(b[4:8]))<<32
}
