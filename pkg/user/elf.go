// Package user implements GoOS's EL0 userspace runtime: per-process isolated
// AArch64 TTBR0_EL1 address spaces, an ELF64 binary loader with W^X enforcement,
// argc/argv stack setup, dynamic heap (SYS_BRK), SVC #0 syscall dispatch with
// safe user-pointer validation, and preemptively scheduled multi-process EL0 execution.
package user

import (
	"errors"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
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

	MaxProcs       = 16
	maxArgc        = 32
	maxArgBytes    = 2048
	maxSysWriteLen = 4096

	// Linux AArch64-compatible syscall numbers (passed in x8).
	SysWrite  uint64 = 64
	SysExit   uint64 = 93
	SysSleep  uint64 = 101
	SysUptime uint64 = 102
	SysYield  uint64 = 124
	SysGetPID uint64 = 172
	SysBrk    uint64 = 214

	// Legacy/compact alias also accepted for SysBrk.
	sysBrkCompat uint64 = 6

	errEBADF  uint64 = ^uint64(8)  // -9  (-EBADF)
	errEFAULT uint64 = ^uint64(13) // -14 (-EFAULT)
	errENOSYS uint64 = ^uint64(37) // -38 (-ENOSYS)

	ecSVC64 uint64 = 0x15

	emAArch64 uint16 = 183
	ptLoad    uint32 = 1
	pfExec    uint32 = 1
	pfWrite   uint32 = 2
)

var (
	ErrBadELF   = errors.New("invalid AArch64 ELF64 binary")
	ErrBadAddr  = errors.New("ELF segment outside EL0 user address window")
	ErrNoMemory = errors.New("out of physical pages for user process")
	ErrBusy     = errors.New("user process table is full")
)

// RetCtx matches UserRetCtx layout in kernel/arch/aarch64/user.S (176 bytes).
type RetCtx struct {
	X19, X20 uint64
	X21, X22 uint64
	X23, X24 uint64
	X25, X26 uint64
	X27, X28 uint64
	FP, LR   uint64
	SP       uint64
	_pad     uint64
	D8, D9   uint64
	D10, D11 uint64
	D12, D13 uint64
	D14, D15 uint64
}

//export enterUserMode
func enterUserMode(entryVA, userSP, argc, argvVA uint64, retCtx *RetCtx) int64

//export exitUserMode
func exitUserMode(retCtx *RetCtx, exitCode int64)

type userProc struct {
	inUse    bool
	running  bool
	exited   bool
	pid      int
	tid      uint32
	rootL1   uintptr
	entry    uintptr
	userSP   uintptr
	argc     uint64
	argvVA   uintptr
	brkBase  uintptr
	brkCur   uintptr
	brkMax   uintptr
	exitCode int64
	retCtx   RetCtx
}

func (p *userProc) waitKey() uintptr {
	return uintptr(unsafe.Pointer(&p.exited))
}

var (
	procs    [MaxProcs]userProc
	procLock ksync.SpinLock
)

// Init registers the EL0 synchronous trap and IRQ-kill handlers with pkg/trap.
func Init() {
	trap.SetLowerSyncHandler(handleLowerSync)
	trap.SetLowerIRQReturnHook(handleLowerIRQReturn)
}

// ExecELF loads and synchronously runs an AArch64 ELF64 binary in an isolated
// EL0 process, returning its exit status (or -11 on EL0 memory fault).
func ExecELF(elf []byte) (int64, error) {
	return ExecELFArgs("el0", elf, nil)
}

// ExecELFArgs loads and synchronously runs an AArch64 ELF64 binary with the
// given process name and argv strings, returning its exit status.
func ExecELFArgs(name string, elfData []byte, args []string) (int64, error) {
	pid, err := SpawnELF(name, elfData, args)
	if err != nil {
		return -1, err
	}
	code, ok := WaitPID(pid)
	if !ok {
		return -1, ErrBadELF
	}
	return code, nil
}

// SpawnELF loads an AArch64 ELF64 binary into a fresh per-process TTBR0_EL1
// address space and spawns a preemptively scheduled kernel task to run it in EL0.
// Returns the process ID (matching its scheduler TID and SYS_GETPID).
func SpawnELF(name string, elfData []byte, args []string) (int, error) {
	if name == "" {
		name = "el0"
	}

	// Reserve a process table slot up front (zero Go-heap allocation).
	slot := -1
	procLock.Lock()
	for i := 0; i < MaxProcs; i++ {
		if !procs[i].inUse {
			procs[i] = userProc{inUse: true}
			slot = i
			break
		}
	}
	procLock.Unlock()
	if slot < 0 {
		return -1, ErrBusy
	}

	releaseSlot := func() {
		procLock.Lock()
		procs[slot] = userProc{}
		procLock.Unlock()
	}

	rootL1, entry, brkBase, userSP, argc, argvVA, err := loadELFImage(elfData, args)
	if err != nil {
		releaseSlot()
		return -1, err
	}

	stackBase := UserStackTop - uintptr(UserStackPgs)*mm.PageSize
	stackGuard := stackBase - mm.PageSize

	procLock.Lock()
	p := &procs[slot]
	p.rootL1 = rootL1
	p.entry = entry
	p.userSP = userSP
	p.argc = argc
	p.argvVA = argvVA
	p.brkBase = brkBase
	p.brkCur = brkBase
	p.brkMax = stackGuard

	tid := sched.SpawnArgWithTTBR0(name, runProcEntry, uintptr(slot), uint64(rootL1))
	if tid == 0 {
		procs[slot] = userProc{}
		procLock.Unlock()
		mm.DestroyUserPageTable(rootL1)
		return -1, ErrNoMemory
	}
	p.tid = tid
	p.pid = int(tid)
	pid := p.pid
	procLock.Unlock()

	return pid, nil
}

// WaitPID blocks the calling task until the EL0 process with the given pid exits,
// reaps its process table slot, and returns (exitCode, true). Returns (-1, false)
// if pid does not correspond to an active or un-reaped user process.
func WaitPID(pid int) (int64, bool) {
	if pid <= 0 {
		return -1, false
	}
	for {
		procLock.Lock()
		idx := -1
		for i := 0; i < MaxProcs; i++ {
			if procs[i].inUse && procs[i].pid == pid {
				idx = i
				break
			}
		}
		if idx < 0 {
			procLock.Unlock()
			return -1, false
		}
		if procs[idx].exited {
			code := procs[idx].exitCode
			procs[idx] = userProc{}
			procLock.Unlock()
			return code, true
		}
		wk := procs[idx].waitKey()
		procLock.SleepOn(wk)
	}
}

func runProcEntry(slot uintptr) {
	p := &procs[slot]

	procLock.Lock()
	p.running = true
	rootL1 := p.rootL1
	entry := p.entry
	userSP := p.userSP
	argc := p.argc
	argvVA := p.argvVA
	procLock.Unlock()

	var exitCode int64
	if sched.IsKilled() {
		exitCode = -9
	} else {
		exitCode = enterUserMode(uint64(entry), uint64(userSP), argc, uint64(argvVA), &p.retCtx)
	}
	sched.SetCurrentTTBR0(0)

	mm.DestroyUserPageTable(rootL1)

	procLock.Lock()
	p.rootL1 = 0
	p.running = false
	p.exitCode = exitCode
	p.exited = true
	wk := p.waitKey()
	procLock.Unlock()

	sched.WakeAll(wk)
}

func procByTID(tid uint32) *userProc {
	if tid == 0 {
		return nil
	}
	procLock.Lock()
	for i := 0; i < MaxProcs; i++ {
		if procs[i].inUse && procs[i].tid == tid {
			p := &procs[i]
			procLock.Unlock()
			return p
		}
	}
	procLock.Unlock()
	return nil
}

func loadELFImage(elf []byte, args []string) (rootL1, entry, brkBase, userSP uintptr, argc uint64, argvVA uintptr, err error) {
	elfLen := uint64(len(elf))
	if elfLen < 64 {
		return 0, 0, 0, 0, 0, 0, ErrBadELF
	}
	if elf[0] != 0x7F || elf[1] != 'E' || elf[2] != 'L' || elf[3] != 'F' {
		return 0, 0, 0, 0, 0, 0, ErrBadELF
	}
	if elf[4] != 2 || elf[5] != 1 { // 64-bit, little-endian
		return 0, 0, 0, 0, 0, 0, ErrBadELF
	}
	if getU16(elf[18:20]) != emAArch64 {
		return 0, 0, 0, 0, 0, 0, ErrBadELF
	}

	stackBase := UserStackTop - uintptr(UserStackPgs)*mm.PageSize
	stackGuard := stackBase - mm.PageSize

	entry = uintptr(getU64(elf[24:32]))
	phoff := getU64(elf[32:40])
	phentsize := uint64(getU16(elf[54:56]))
	phnum := uint64(getU16(elf[56:58]))

	// Overflow-safe validation of entry point and program header table bounds.
	if entry < UserBaseVA || entry >= stackGuard {
		return 0, 0, 0, 0, 0, 0, ErrBadELF
	}
	if phentsize < 56 || phnum == 0 || phnum > 64 || phoff > elfLen || phnum > (elfLen-phoff)/phentsize {
		return 0, 0, 0, 0, 0, 0, ErrBadELF
	}

	rootL1, ok := mm.NewUserPageTable()
	if !ok {
		return 0, 0, 0, 0, 0, 0, ErrNoMemory
	}

	fail := func(e error) (uintptr, uintptr, uintptr, uintptr, uint64, uintptr, error) {
		mm.DestroyUserPageTable(rootL1)
		return 0, 0, 0, 0, 0, 0, e
	}

	maxSegEnd := UserBaseVA
	hasExec := false

	// Load PT_LOAD segments into fresh PMM pages mapped in this process's TTBR0.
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
		// Enforce W^X: reject segments that are both writable and executable.
		if (pFlags&pfWrite != 0) && (pFlags&pfExec != 0) {
			return fail(ErrBadELF)
		}
		// Overflow-safe file and virtual address range checks.
		if pFilesz > pMemsz || pOffset > elfLen || pFilesz > elfLen-pOffset {
			return fail(ErrBadAddr)
		}
		if pVaddr < UserBaseVA || pVaddr >= UserLimitVA || uint64(pMemsz) > uint64(UserLimitVA-pVaddr) {
			return fail(ErrBadAddr)
		}

		pageStart := pVaddr &^ (mm.PageSize - 1)
		segEnd := pVaddr + uintptr(pMemsz)
		pageEnd := (segEnd + mm.PageSize - 1) &^ (mm.PageSize - 1)

		// Prevent PT_LOAD segments from colliding with the user stack or its guard page.
		if pageStart < UserStackTop && pageEnd > stackGuard {
			return fail(ErrBadAddr)
		}
		if pageEnd <= stackGuard && pageEnd > maxSegEnd {
			maxSegEnd = pageEnd
		}

		mmuFlags := mm.FlagsUserRO
		if pFlags&pfExec != 0 {
			mmuFlags = mm.FlagsUserRX
			hasExec = true
		} else if pFlags&pfWrite != 0 {
			mmuFlags = mm.FlagsUserRW
		}

		for va := pageStart; va < pageEnd; va += mm.PageSize {
			pa, existingAttrs, exists := mm.TranslateIn(rootL1, va)
			if !exists {
				pa, ok = mm.AllocPage()
				if !ok {
					return fail(ErrNoMemory)
				}
				if !mm.MapPage4KIn(rootL1, va, pa, mmuFlags) {
					mm.FreePage(pa)
					return fail(ErrNoMemory)
				}
			} else {
				// Enforce W^X across overlapping segment boundaries on the same page.
				wasWritable := (existingAttrs & mm.AttrAPROBit) == 0
				wasExec := (existingAttrs & (1 << 54)) == 0 // UXN == 0
				if (wasWritable && pFlags&pfExec != 0) || (wasExec && pFlags&pfWrite != 0) {
					return fail(ErrBadELF)
				}
				if (pFlags&pfExec != 0 && !wasExec) || (pFlags&pfWrite != 0 && !wasWritable) {
					if !mm.MapPage4KIn(rootL1, va, pa, mmuFlags) {
						return fail(ErrNoMemory)
					}
				}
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

			if pFlags&pfExec != 0 {
				mm.CleanDCacheRange(pa, mm.PageSize)
			}
		}
	}

	if hasExec {
		mm.SyncICache()
	}

	// Map 16 KiB non-executable user stack (W^X) with an unmapped 4 KiB guard page below it.
	for i := 0; i < UserStackPgs; i++ {
		va := stackBase + uintptr(i)*mm.PageSize
		pa, ok := mm.AllocPage()
		if !ok {
			return fail(ErrNoMemory)
		}
		if !mm.MapPage4KIn(rootL1, va, pa, mm.FlagsUserRW) {
			mm.FreePage(pa)
			return fail(ErrNoMemory)
		}
	}

	// Populate argc / argv strings and pointer table at the top of the user stack.
	userSP, argc, argvVA, ok = setupUserArgv(rootL1, args)
	if !ok {
		return fail(ErrBadAddr)
	}

	brkBase = maxSegEnd
	return rootL1, entry, brkBase, userSP, argc, argvVA, nil
}

func setupUserArgv(rootL1 uintptr, args []string) (userSP uintptr, argc uint64, argvVA uintptr, ok bool) {
	sp := UserStackTop
	if len(args) == 0 {
		return sp &^ uintptr(15), 0, 0, true
	}

	var argVAs [maxArgc]uintptr
	count := 0
	totalBytes := 0

	for i := 0; i < len(args) && count < maxArgc; i++ {
		s := args[i]
		n := len(s) + 1
		if totalBytes+n > maxArgBytes {
			break
		}
		sp -= uintptr(n)
		if !copyStringToUser(rootL1, sp, s) {
			return 0, 0, 0, false
		}
		argVAs[count] = sp
		count++
		totalBytes += n
	}

	if count > 0 {
		sp &= ^uintptr(7)
		sp -= uintptr(count+1) * 8
		argvVA = sp
		for i := 0; i < count; i++ {
			if !writeUserU64(rootL1, argvVA+uintptr(i)*8, uint64(argVAs[i])) {
				return 0, 0, 0, false
			}
		}
		if !writeUserU64(rootL1, argvVA+uintptr(count)*8, 0) {
			return 0, 0, 0, false
		}
	}

	// AArch64 ABI requires SP to be 16-byte aligned on entry.
	userSP = sp &^ uintptr(15)
	return userSP, uint64(count), argvVA, true
}

func copyStringToUser(rootL1, dstVA uintptr, s string) bool {
	var nul [1]byte
	for i := 0; i < len(s); i++ {
		b := [1]byte{s[i]}
		if !copyToUser(rootL1, dstVA+uintptr(i), b[:]) {
			return false
		}
	}
	return copyToUser(rootL1, dstVA+uintptr(len(s)), nul[:])
}

func writeUserU64(rootL1, dstVA uintptr, val uint64) bool {
	var buf [8]byte
	buf[0] = byte(val)
	buf[1] = byte(val >> 8)
	buf[2] = byte(val >> 16)
	buf[3] = byte(val >> 24)
	buf[4] = byte(val >> 32)
	buf[5] = byte(val >> 40)
	buf[6] = byte(val >> 48)
	buf[7] = byte(val >> 56)
	return copyToUser(rootL1, dstVA, buf[:])
}

func validateUserReadable(rootL1, userVA, length uintptr) bool {
	if length == 0 {
		return true
	}
	// Overflow-safe bounds check inside EL0 VA window.
	if userVA < UserBaseVA || userVA >= UserLimitVA || length > UserLimitVA-userVA {
		return false
	}
	end := userVA + length
	for va := userVA &^ (mm.PageSize - 1); va < end; va += mm.PageSize {
		_, attrs, ok := mm.TranslateIn(rootL1, va)
		if !ok || (attrs&mm.AttrAPUserBit) == 0 {
			return false
		}
	}
	return true
}

func copyFromUser(rootL1, userVA uintptr, dst []byte) bool {
	n := uintptr(len(dst))
	if n == 0 {
		return true
	}
	if userVA < UserBaseVA || userVA >= UserLimitVA || n > UserLimitVA-userVA {
		return false
	}
	off := uintptr(0)
	for off < n {
		va := userVA + off
		pa, attrs, ok := mm.TranslateIn(rootL1, va)
		if !ok || (attrs&mm.AttrAPUserBit) == 0 {
			return false
		}
		pageRem := mm.PageSize - (va & (mm.PageSize - 1))
		chunk := n - off
		if chunk > pageRem {
			chunk = pageRem
		}
		src := unsafe.Slice((*byte)(unsafe.Pointer(pa)), chunk)
		copy(dst[off:off+chunk], src)
		off += chunk
	}
	return true
}

func copyToUser(rootL1, userVA uintptr, src []byte) bool {
	n := uintptr(len(src))
	if n == 0 {
		return true
	}
	if userVA < UserBaseVA || userVA >= UserLimitVA || n > UserLimitVA-userVA {
		return false
	}
	off := uintptr(0)
	for off < n {
		va := userVA + off
		pa, attrs, ok := mm.TranslateIn(rootL1, va)
		if !ok || (attrs&mm.AttrAPUserBit) == 0 || (attrs&mm.AttrAPROBit) != 0 {
			return false
		}
		pageRem := mm.PageSize - (va & (mm.PageSize - 1))
		chunk := n - off
		if chunk > pageRem {
			chunk = pageRem
		}
		dst := unsafe.Slice((*byte)(unsafe.Pointer(pa)), chunk)
		copy(dst, src[off:off+chunk])
		off += chunk
	}
	return true
}

func handleSysBrk(p *userProc, req uintptr) uintptr {
	if req == 0 {
		return p.brkCur
	}
	if req < p.brkBase || req > p.brkMax {
		return p.brkCur
	}

	oldPageEnd := (p.brkCur + mm.PageSize - 1) &^ (mm.PageSize - 1)
	newPageEnd := (req + mm.PageSize - 1) &^ (mm.PageSize - 1)

	if newPageEnd > oldPageEnd {
		// Map new zeroed RW-NX pages on demand; roll back completely on OOM.
		for va := oldPageEnd; va < newPageEnd; va += mm.PageSize {
			pa, ok := mm.AllocPage()
			if !ok {
				for r := oldPageEnd; r < va; r += mm.PageSize {
					if rpa, rok := mm.UnmapPage4KIn(p.rootL1, r); rok {
						mm.FreePage(rpa)
					}
				}
				return p.brkCur
			}
			if !mm.MapPage4KIn(p.rootL1, va, pa, mm.FlagsUserRW) {
				mm.FreePage(pa)
				for r := oldPageEnd; r < va; r += mm.PageSize {
					if rpa, rok := mm.UnmapPage4KIn(p.rootL1, r); rok {
						mm.FreePage(rpa)
					}
				}
				return p.brkCur
			}
		}
	} else if newPageEnd < oldPageEnd {
		// Release shrunk pages back to the PMM.
		for va := newPageEnd; va < oldPageEnd; va += mm.PageSize {
			if pa, ok := mm.UnmapPage4KIn(p.rootL1, va); ok {
				mm.FreePage(pa)
			}
		}
	}

	p.brkCur = req
	return p.brkCur
}

func handleLowerIRQReturn() {
	if !sched.IsKilled() {
		return
	}
	p := procByTID(sched.CurrentID())
	if p != nil && p.running {
		exitUserMode(&p.retCtx, -9)
	}
}

func handleLowerSync(frame *trap.TrapFrame, esr uint64, far uint64) {
	p := procByTID(sched.CurrentID())
	ec := (esr >> 26) & 0x3F
	if ec != ecSVC64 {
		// Unprivileged EL0 fault (for example, touching kernel RAM or writing RO code):
		// isolate and kill only this user process.
		kfmt.Printf("[el0-fault] Killed user process: EC=0x%02x (%s) ELR=%p FAR=%p\n",
			ec, trap.DecodeEC(ec), frame.ELR, far)
		if p != nil && p.running {
			exitUserMode(&p.retCtx, -11)
		}
		return
	}

	if p == nil || !p.running {
		frame.X[0] = errEFAULT
		return
	}

	sysNum := frame.X[8]
	switch sysNum {
	case SysWrite:
		fd := frame.X[0]
		bufVA := uintptr(frame.X[1])
		length := uintptr(frame.X[2])
		if fd != 1 && fd != 2 {
			frame.X[0] = errEBADF
			return
		}
		if length > maxSysWriteLen || !validateUserReadable(p.rootL1, bufVA, length) {
			frame.X[0] = errEFAULT
			return
		}
		// Copy via verified physical pages in stack chunks so EL1 never dereferences user VAs.
		var kbuf [256]byte
		written := uintptr(0)
		for written < length {
			chunk := length - written
			if chunk > uintptr(len(kbuf)) {
				chunk = uintptr(len(kbuf))
			}
			if !copyFromUser(p.rootL1, bufVA+written, kbuf[:chunk]) {
				frame.X[0] = errEFAULT
				return
			}
			psci.EnableIRQs()
			for i := uintptr(0); i < chunk; i++ {
				kfmt.Printf("%c", kbuf[i])
			}
			psci.DisableIRQs()
			written += chunk
		}
		frame.X[0] = uint64(length)

	case SysExit:
		code := int64(frame.X[0])
		exitUserMode(&p.retCtx, code)

	case SysGetPID:
		frame.X[0] = uint64(p.pid)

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

	case SysBrk, sysBrkCompat:
		req := uintptr(frame.X[0])
		frame.X[0] = uint64(handleSysBrk(p, req))

	default:
		kfmt.Printf("[el0-syscall] Unknown syscall #%u from ELR=%p\n", sysNum, frame.ELR)
		frame.X[0] = errENOSYS
	}

	if sched.IsKilled() {
		exitUserMode(&p.retCtx, -9)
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
