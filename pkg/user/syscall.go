package user

import (
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/kfmt"
	"github.com/JackFurton/operating-system-in-go/pkg/net"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/trap"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	// Linux AArch64-compatible POSIX syscall numbers (passed in x8).
	SysGetcwd     uint64 = 17
	SysDup2       uint64 = 24
	SysMkdir      uint64 = 34
	SysUnlink     uint64 = 35
	SysRename     uint64 = 38
	SysChdir      uint64 = 49
	SysOpen       uint64 = 56
	SysClose      uint64 = 57
	SysPipe       uint64 = 59
	SysGetdents   uint64 = 61
	SysLseek      uint64 = 62
	SysRead       uint64 = 63
	SysWrite      uint64 = 64
	SysStat       uint64 = 80
	SysExit       uint64 = 93
	SysSleep      uint64 = 101
	SysUptime     uint64 = 102
	SysYield      uint64 = 124
	SysKill       uint64 = 129
	SysGetPID     uint64 = 172
	SysSocket     uint64 = 198
	SysConnect    uint64 = 203
	SysSendto     uint64 = 206
	SysRecvfrom   uint64 = 207
	SysBrk        uint64 = 214
	SysSpawn      uint64 = 220
	SysWaitPID    uint64 = 260
	SysHTTPGet    uint64 = 300
	SysDNSResolve uint64 = 301

	// Legacy/compact alias also accepted for SysBrk.
	sysBrkCompat uint64 = 6

	maxSysIOLen    = 65536
	maxHTTPBufLen  = 256 * 1024
	userStatSize   = 24
	userDirentSize = 64

	// Negative POSIX errno values encoded as two's-complement uint64.
	errEPERM           uint64 = ^uint64(0)   // -1
	errENOENT          uint64 = ^uint64(1)   // -2
	errESRCH           uint64 = ^uint64(2)   // -3
	errEINTR           uint64 = ^uint64(3)   // -4
	errEIO             uint64 = ^uint64(4)   // -5
	errENOEXEC         uint64 = ^uint64(7)   // -8
	errEBADF           uint64 = ^uint64(8)   // -9
	errECHILD          uint64 = ^uint64(9)   // -10
	errEAGAIN          uint64 = ^uint64(10)  // -11
	errENOMEM          uint64 = ^uint64(11)  // -12
	errEACCES          uint64 = ^uint64(12)  // -13
	errEFAULT          uint64 = ^uint64(13)  // -14
	errEEXIST          uint64 = ^uint64(16)  // -17
	errENOTDIR         uint64 = ^uint64(19)  // -20
	errEISDIR          uint64 = ^uint64(20)  // -21
	errEINVAL          uint64 = ^uint64(21)  // -22
	errEMFILE          uint64 = ^uint64(23)  // -24
	errENOSPC          uint64 = ^uint64(27)  // -28
	errESPIPE          uint64 = ^uint64(28)  // -29
	errEROFS           uint64 = ^uint64(29)  // -30
	errEPIPE           uint64 = ^uint64(31)  // -32
	errERANGE          uint64 = ^uint64(33)  // -34
	errENAMETOOLONG    uint64 = ^uint64(35)  // -36
	errENOSYS          uint64 = ^uint64(37)  // -38
	errENOTEMPTY       uint64 = ^uint64(38)  // -39
	errENOTSOCK        uint64 = ^uint64(87)  // -88
	errEDESTADDRREQ    uint64 = ^uint64(88)  // -89
	errEMSGSIZE        uint64 = ^uint64(89)  // -90
	errEPROTONOSUPPORT uint64 = ^uint64(92)  // -93
	errEOPNOTSUPP      uint64 = ^uint64(94)  // -95
	errEAFNOSUPPORT    uint64 = ^uint64(96)  // -97
	errENETUNREACH     uint64 = ^uint64(100) // -101
	errECONNRESET      uint64 = ^uint64(103) // -104
	errEISCONN         uint64 = ^uint64(105) // -106
	errENOTCONN        uint64 = ^uint64(106) // -107
	errETIMEDOUT       uint64 = ^uint64(109) // -110
	errECONNREFUSED    uint64 = ^uint64(110) // -111
)

func vfsErrToErrno(err error) uint64 {
	switch err {
	case nil:
		return 0
	case vfs.ErrNotFound:
		return errENOENT
	case vfs.ErrExists:
		return errEEXIST
	case vfs.ErrNotDir:
		return errENOTDIR
	case vfs.ErrIsDir:
		return errEISDIR
	case vfs.ErrReadOnly:
		return errEROFS
	case vfs.ErrNoSpace:
		return errENOSPC
	case vfs.ErrInvalidPath, vfs.ErrInvalid:
		return errEINVAL
	case vfs.ErrNotEmpty:
		return errENOTEMPTY
	case vfs.ErrClosed:
		return errEBADF
	case vfs.ErrBrokenPipe:
		return errEPIPE
	case vfs.ErrUnsupported:
		return errENOSYS
	case errConsoleIntr:
		return errEINTR
	case errSockNotConn:
		return errENOTCONN
	case errSockAgain:
		return errEAGAIN
	case net.ErrNoNetwork, net.ErrNoRoute, net.ErrDNSFailed:
		return errENETUNREACH
	case net.ErrTimeout:
		return errETIMEDOUT
	case net.ErrReset:
		return errECONNRESET
	case net.ErrClosed:
		return errEPIPE
	case net.ErrConnFull:
		return errEAGAIN
	default:
		return errEIO
	}
}

func resolveUserPath(p *userProc, path string) string {
	if len(path) > 0 && path[0] == '/' {
		return vfs.CleanPath(path)
	}
	base := p.cwd
	if base == "" {
		base = "/"
	}
	if base == "/" {
		return vfs.CleanPath("/" + path)
	}
	return vfs.CleanPath(base + "/" + path)
}

// dispatchSyscall runs with IRQs enabled (except SysExit which is handled
// before entering dispatchSyscall) so blocking VFS/pipe/net/waitpid calls can
// be preempted cleanly.
func dispatchSyscall(p *userProc, frame *trap.TrapFrame) uint64 {
	sysNum := frame.X[8]
	switch sysNum {
	case SysGetcwd:
		return sysGetcwd(p, uintptr(frame.X[0]), uintptr(frame.X[1]))
	case SysChdir:
		return sysChdir(p, uintptr(frame.X[0]))
	case SysRead:
		return sysRead(p, frame.X[0], uintptr(frame.X[1]), uintptr(frame.X[2]))
	case SysWrite:
		return sysWrite(p, frame.X[0], uintptr(frame.X[1]), uintptr(frame.X[2]))
	case SysOpen:
		return sysOpen(p, uintptr(frame.X[0]), int(frame.X[1]))
	case SysClose:
		return sysClose(p, frame.X[0])
	case SysLseek:
		return sysLseek(p, frame.X[0], int64(frame.X[1]), int(frame.X[2]))
	case SysStat:
		return sysStat(p, uintptr(frame.X[0]), uintptr(frame.X[1]))
	case SysGetdents:
		return sysGetdents(p, frame.X[0], uintptr(frame.X[1]), uintptr(frame.X[2]))
	case SysMkdir:
		return sysMkdir(p, uintptr(frame.X[0]))
	case SysUnlink:
		return sysUnlink(p, uintptr(frame.X[0]))
	case SysRename:
		return sysRename(p, uintptr(frame.X[0]), uintptr(frame.X[1]))
	case SysPipe:
		return sysPipe(p, uintptr(frame.X[0]))
	case SysDup2:
		return sysDup2(p, frame.X[0], frame.X[1])
	case SysSpawn:
		return sysSpawn(p, uintptr(frame.X[0]), uintptr(frame.X[1]), uintptr(frame.X[2]))
	case SysWaitPID:
		return sysWaitPID(p, int64(frame.X[0]), uintptr(frame.X[1]))
	case SysKill:
		return sysKill(p, int64(frame.X[0]), int64(frame.X[1]))
	case SysSocket:
		return sysSocket(p, frame.X[0], frame.X[1], frame.X[2])
	case SysConnect:
		return sysConnect(p, frame.X[0], uintptr(frame.X[1]), uintptr(frame.X[2]))
	case SysSendto:
		return sysSendto(p, frame.X[0], uintptr(frame.X[1]), uintptr(frame.X[2]), frame.X[3], uintptr(frame.X[4]), uintptr(frame.X[5]))
	case SysRecvfrom:
		return sysRecvfrom(p, frame.X[0], uintptr(frame.X[1]), uintptr(frame.X[2]), frame.X[3], uintptr(frame.X[4]), uintptr(frame.X[5]))
	case SysHTTPGet:
		return sysHTTPGet(p, uintptr(frame.X[0]), uintptr(frame.X[1]), uintptr(frame.X[2]), uintptr(frame.X[3]))
	case SysDNSResolve:
		return sysDNSResolve(p, uintptr(frame.X[0]), uintptr(frame.X[1]))
	case SysGetPID:
		return uint64(p.pid)
	case SysUptime:
		return timer.UptimeMs()
	case SysYield:
		sched.Yield()
		return 0
	case SysSleep:
		ms := frame.X[0]
		if ms > 5000 {
			ms = 5000
		}
		sched.SleepMs(ms)
		return 0
	case SysBrk, sysBrkCompat:
		return uint64(handleSysBrk(p, uintptr(frame.X[0])))
	default:
		kfmt.Printf("[el0-syscall] Unknown syscall #%u from ELR=%p\n", sysNum, frame.ELR)
		return errENOSYS
	}
}

func sysGetcwd(p *userProc, bufVA, bufLen uintptr) uint64 {
	if bufLen == 0 {
		return errEINVAL
	}
	if bufLen > maxSysIOLen {
		bufLen = maxSysIOLen
	}
	if !validateUserWritable(p.rootL1, bufVA, bufLen) {
		return errEFAULT
	}
	cwd := p.cwd
	if cwd == "" {
		cwd = "/"
	}
	need := uintptr(len(cwd) + 1)
	if bufLen < need {
		return errERANGE
	}
	if !copyStringToUser(p.rootL1, bufVA, cwd) {
		return errEFAULT
	}
	return uint64(need)
}

func sysChdir(p *userProc, pathVA uintptr) uint64 {
	rawPath, errno := copyCStringFromUser(p.rootL1, pathVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawPath) == 0 {
		return errENOENT
	}
	absPath := resolveUserPath(p, rawPath)
	st, err := vfs.Stat(absPath)
	if err != nil {
		return vfsErrToErrno(err)
	}
	if st.Type != vfs.TypeDir {
		return errENOTDIR
	}
	p.cwd = absPath
	return 0
}

func sysRead(p *userProc, fd uint64, bufVA, length uintptr) uint64 {
	of := getFD(p, fd)
	if of == nil || of.file == nil {
		return errEBADF
	}
	if length == 0 {
		return 0
	}
	if length > maxSysIOLen {
		length = maxSysIOLen
	}
	// Validate destination buffer writability BEFORE reading from the file/pipe
	// so an invalid/kernel/RO pointer returns -EFAULT without losing data.
	if !validateUserWritable(p.rootL1, bufVA, length) {
		return errEFAULT
	}

	var kbuf [1024]byte
	chunk := length
	if chunk > uintptr(len(kbuf)) {
		chunk = uintptr(len(kbuf))
	}
	n, err := of.file.Read(kbuf[:chunk])
	if n > 0 {
		if !copyToUser(p.rootL1, bufVA, kbuf[:n]) {
			return errEFAULT
		}
		return uint64(n)
	}
	if err == io.EOF {
		return 0
	}
	if err != nil {
		return vfsErrToErrno(err)
	}
	return 0
}

func sysWrite(p *userProc, fd uint64, bufVA, length uintptr) uint64 {
	of := getFD(p, fd)
	if of == nil || of.file == nil {
		return errEBADF
	}
	if length == 0 {
		return 0
	}
	if length > maxSysIOLen {
		length = maxSysIOLen
	}
	if !validateUserReadable(p.rootL1, bufVA, length) {
		return errEFAULT
	}

	var kbuf [512]byte
	written := uintptr(0)
	for written < length {
		chunk := length - written
		if chunk > uintptr(len(kbuf)) {
			chunk = uintptr(len(kbuf))
		}
		if !copyFromUser(p.rootL1, bufVA+written, kbuf[:chunk]) {
			if written > 0 {
				return uint64(written)
			}
			return errEFAULT
		}
		n, err := of.file.Write(kbuf[:chunk])
		written += uintptr(n)
		if err != nil {
			if written > 0 {
				return uint64(written)
			}
			return vfsErrToErrno(err)
		}
		if n == 0 {
			break
		}
	}
	return uint64(written)
}

func sysOpen(p *userProc, pathVA uintptr, flags int) uint64 {
	rawPath, errno := copyCStringFromUser(p.rootL1, pathVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawPath) == 0 {
		return errENOENT
	}
	path := resolveUserPath(p, rawPath)

	// Ensure a free FD slot exists before opening.
	slot := -1
	for i := 0; i < MaxFDs; i++ {
		if p.fds[i] == nil {
			slot = i
			break
		}
	}
	if slot < 0 {
		return errEMFILE
	}

	// Support opening directories read-only so SYS_GETDENTS can stream entries.
	if st, err := vfs.Stat(path); err == nil && st.Type == vfs.TypeDir {
		if (flags & vfs.O_ACCMOD) != vfs.O_RDONLY {
			return errEISDIR
		}
		df, derr := openDirFile(path)
		if derr != nil {
			return vfsErrToErrno(derr)
		}
		of := allocOpenFile(df)
		if of == nil {
			_ = df.Close()
			return errEMFILE
		}
		p.fds[slot] = of
		return uint64(slot)
	}

	f, err := vfs.Open(path, flags)
	if err != nil {
		return vfsErrToErrno(err)
	}
	of := allocOpenFile(f)
	if of == nil {
		_ = f.Close()
		return errEMFILE
	}
	p.fds[slot] = of
	return uint64(slot)
}

func sysClose(p *userProc, fd uint64) uint64 {
	if fd >= MaxFDs || p.fds[fd] == nil {
		return errEBADF
	}
	of := p.fds[fd]
	p.fds[fd] = nil
	of.release()
	return 0
}

func sysLseek(p *userProc, fd uint64, offset int64, whence int) uint64 {
	of := getFD(p, fd)
	if of == nil || of.file == nil {
		return errEBADF
	}
	if whence != vfs.SeekStart && whence != vfs.SeekCurrent && whence != vfs.SeekEnd {
		return errEINVAL
	}
	pos, err := of.file.Seek(offset, whence)
	if err != nil {
		if err == vfs.ErrUnsupported {
			return errESPIPE
		}
		return vfsErrToErrno(err)
	}
	return uint64(pos)
}

func sysStat(p *userProc, pathVA, statVA uintptr) uint64 {
	rawPath, errno := copyCStringFromUser(p.rootL1, pathVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawPath) == 0 {
		return errENOENT
	}
	path := resolveUserPath(p, rawPath)
	if !validateUserWritable(p.rootL1, statVA, userStatSize) {
		return errEFAULT
	}
	st, err := vfs.Stat(path)
	if err != nil {
		return vfsErrToErrno(err)
	}
	var raw [userStatSize]byte
	putU64(raw[0:8], uint64(st.Size))
	var isDir uint32
	if st.Type == vfs.TypeDir {
		isDir = 1
	}
	putU32(raw[8:12], isDir)
	putU32(raw[12:16], uint32(st.Type))
	putU64(raw[16:24], st.ModTime)
	if !copyToUser(p.rootL1, statVA, raw[:]) {
		return errEFAULT
	}
	return 0
}

func encodeDirent(dst []byte, e vfs.Entry) {
	for i := 0; i < userDirentSize; i++ {
		dst[i] = 0
	}
	putU32(dst[0:4], uint32(e.Type))
	putU32(dst[4:8], e.Size)
	putU64(dst[8:16], e.ModTime)
	n := len(e.Name)
	if n > 47 {
		n = 47
	}
	copy(dst[16:16+n], e.Name[:n])
	dst[16+n] = 0
}

// sysGetdents streams fixed 64-byte user_dirent records from an open directory FD
// (or directly from a user path pointer when fdOrPath is in [UserBaseVA, UserLimitVA)).
func sysGetdents(p *userProc, fdOrPath uint64, bufVA, bufLen uintptr) uint64 {
	if bufLen == 0 {
		return 0
	}
	if bufLen < userDirentSize {
		return errEINVAL
	}
	if bufLen > maxSysIOLen {
		bufLen = maxSysIOLen
	}
	if !validateUserWritable(p.rootL1, bufVA, bufLen) {
		return errEFAULT
	}

	maxCount := int(bufLen / userDirentSize)
	var entries []vfs.Entry

	if fdOrPath >= uint64(UserBaseVA) && fdOrPath < uint64(UserLimitVA) {
		rawPath, errno := copyCStringFromUser(p.rootL1, uintptr(fdOrPath), maxUserPathLen)
		if errno != 0 {
			return errno
		}
		if len(rawPath) == 0 {
			return errENOENT
		}
		path := resolveUserPath(p, rawPath)
		list, err := vfs.List(path)
		if err != nil {
			return vfsErrToErrno(err)
		}
		if len(list) > maxCount {
			list = list[:maxCount]
		}
		entries = list
	} else {
		of := getFD(p, fdOrPath)
		if of == nil || of.file == nil {
			return errEBADF
		}
		df, ok := of.file.(*dirFile)
		if !ok {
			return errENOTDIR
		}
		entries = df.nextEntries(maxCount)
	}

	var rec [userDirentSize]byte
	written := uintptr(0)
	for i := 0; i < len(entries); i++ {
		encodeDirent(rec[:], entries[i])
		if !copyToUser(p.rootL1, bufVA+written, rec[:]) {
			return errEFAULT
		}
		written += userDirentSize
	}
	return uint64(written)
}

func sysMkdir(p *userProc, pathVA uintptr) uint64 {
	rawPath, errno := copyCStringFromUser(p.rootL1, pathVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawPath) == 0 {
		return errENOENT
	}
	path := resolveUserPath(p, rawPath)
	if err := vfs.Mkdir(path); err != nil {
		return vfsErrToErrno(err)
	}
	return 0
}

func sysUnlink(p *userProc, pathVA uintptr) uint64 {
	rawPath, errno := copyCStringFromUser(p.rootL1, pathVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawPath) == 0 {
		return errENOENT
	}
	path := resolveUserPath(p, rawPath)
	if err := vfs.Remove(path); err != nil {
		return vfsErrToErrno(err)
	}
	return 0
}

func sysRename(p *userProc, oldVA, newVA uintptr) uint64 {
	rawOld, errno := copyCStringFromUser(p.rootL1, oldVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	rawNew, errno := copyCStringFromUser(p.rootL1, newVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawOld) == 0 || len(rawNew) == 0 {
		return errENOENT
	}
	oldPath := resolveUserPath(p, rawOld)
	newPath := resolveUserPath(p, rawNew)
	if err := vfs.Rename(oldPath, newPath); err != nil {
		return vfsErrToErrno(err)
	}
	return 0
}

func sysPipe(p *userProc, fdsVA uintptr) uint64 {
	if !validateUserWritable(p.rootL1, fdsVA, 8) {
		return errEFAULT
	}
	rfd, wfd, ok := allocTwoFDs(p)
	if !ok {
		return errEMFILE
	}
	r, w := vfs.Pipe()
	ofR := allocOpenFile(r)
	if ofR == nil {
		_ = r.Close()
		_ = w.Close()
		return errEMFILE
	}
	ofW := allocOpenFile(w)
	if ofW == nil {
		ofR.release()
		_ = w.Close()
		return errEMFILE
	}

	var pair [8]byte
	putU32(pair[0:4], uint32(rfd))
	putU32(pair[4:8], uint32(wfd))
	if !copyToUser(p.rootL1, fdsVA, pair[:]) {
		ofR.release()
		ofW.release()
		return errEFAULT
	}
	p.fds[rfd] = ofR
	p.fds[wfd] = ofW
	return 0
}

func sysDup2(p *userProc, oldfd, newfd uint64) uint64 {
	if oldfd >= MaxFDs || newfd >= MaxFDs {
		return errEBADF
	}
	src := p.fds[oldfd]
	if src == nil {
		return errEBADF
	}
	if oldfd == newfd {
		return newfd
	}
	oldTarget := p.fds[newfd]
	src.incRef()
	p.fds[newfd] = src
	if oldTarget != nil {
		oldTarget.release()
	}
	return newfd
}

func sysSpawn(p *userProc, pathVA, argvVA, fdsVA uintptr) uint64 {
	rawPath, errno := copyCStringFromUser(p.rootL1, pathVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if len(rawPath) == 0 {
		return errENOENT
	}
	path := resolveUserPath(p, rawPath)

	var argsBuf [maxArgc]string
	argc := 0
	if argvVA != 0 {
		for argc < maxArgc {
			ptr, ok := readUserU64(p.rootL1, argvVA+uintptr(argc)*8)
			if !ok {
				return errEFAULT
			}
			if ptr == 0 {
				break
			}
			argStr, aerrno := copyCStringFromUser(p.rootL1, uintptr(ptr), maxUserPathLen)
			if aerrno != 0 {
				return aerrno
			}
			argsBuf[argc] = argStr
			argc++
		}
		if argc == maxArgc {
			termPtr, ok := readUserU64(p.rootL1, argvVA+uintptr(maxArgc)*8)
			if !ok {
				return errEFAULT
			}
			if termPtr != 0 {
				return errEINVAL
			}
		}
	}
	var args []string
	if argc == 0 {
		argsBuf[0] = path
		args = argsBuf[:1]
	} else {
		args = argsBuf[:argc]
	}

	// Resolve inherited FDs (stdin=0, stdout=1, stderr=2).
	var childFDs [3]*openFile
	var fdMap [3]int32
	if fdsVA != 0 {
		if !validateUserReadable(p.rootL1, fdsVA, 12) {
			return errEFAULT
		}
		for i := 0; i < 3; i++ {
			v, ok := readUserI32(p.rootL1, fdsVA+uintptr(i)*4)
			if !ok {
				return errEFAULT
			}
			fdMap[i] = v
		}
	} else {
		fdMap = [3]int32{-1, -1, -1}
	}

	for i := 0; i < 3; i++ {
		srcFD := i
		explicit := false
		if fdMap[i] >= 0 {
			srcFD = int(fdMap[i])
			explicit = true
		} else if fdMap[i] < -1 {
			return errEBADF
		}
		if srcFD < 0 || srcFD >= MaxFDs {
			return errEBADF
		}
		if p.fds[srcFD] == nil {
			if explicit {
				return errEBADF
			}
			// If parent closed its own std fd and didn't override, child gets nil (closed) fd.
			childFDs[i] = nil
			continue
		}
		childFDs[i] = p.fds[srcFD]
	}

	elfData, err := vfs.ReadFile(path)
	if err != nil {
		return vfsErrToErrno(err)
	}

	pid, serr := spawnELFWithOpenFiles(path, elfData, args, childFDs, p.pid, p.cwd)
	if serr != nil {
		switch serr {
		case ErrBadELF, ErrBadAddr:
			return errENOEXEC
		case ErrNoMemory:
			return errENOMEM
		case ErrBusy:
			return errEAGAIN
		default:
			return errEIO
		}
	}
	return uint64(pid)
}

func sysWaitPID(p *userProc, pid int64, statusVA uintptr) uint64 {
	if pid <= 0 || int(pid) == p.pid {
		return errECHILD
	}
	if statusVA != 0 && !validateUserWritable(p.rootL1, statusVA, 8) {
		return errEFAULT
	}
	code, ok := waitPIDChecked(int(pid), p.pid)
	if !ok {
		return errECHILD
	}
	if statusVA != 0 {
		if !writeUserU64(p.rootL1, statusVA, uint64(code)) {
			return errEFAULT
		}
	}
	return uint64(pid)
}

func sysKill(p *userProc, pid int64, sig int64) uint64 {
	if pid <= 0 || sig < 0 || sig > 64 {
		return errEINVAL
	}
	var targetTID uint32
	procLock.Lock()
	for i := 0; i < MaxProcs; i++ {
		if procs[i].inUse && !procs[i].exited && procs[i].pid == int(pid) {
			targetTID = procs[i].tid
			break
		}
	}
	procLock.Unlock()
	if targetTID == 0 {
		return errESRCH
	}
	if sig == 0 {
		return 0
	}
	if !sched.Kill(targetTID) {
		return errESRCH
	}
	return 0
}

func sysHTTPGet(p *userProc, urlVA, bufVA, bufLen, statusVA uintptr) uint64 {
	rawURL, errno := copyCStringFromUser(p.rootL1, urlVA, 512)
	if errno != 0 {
		return errno
	}
	if bufLen > maxHTTPBufLen {
		bufLen = maxHTTPBufLen
	}
	if bufLen > 0 && !validateUserWritable(p.rootL1, bufVA, bufLen) {
		return errEFAULT
	}
	if statusVA != 0 && !validateUserWritable(p.rootL1, statusVA, 8) {
		return errEFAULT
	}

	statusCode, body, err := net.HTTPGet(rawURL)
	if err != nil {
		switch err {
		case net.ErrBadURL, net.ErrUnsupportedScheme:
			return errEINVAL
		case net.ErrNoNetwork, net.ErrDNSFailed, net.ErrTimeout:
			return errENETUNREACH
		default:
			return errEIO
		}
	}

	if statusVA != 0 {
		if !writeUserU64(p.rootL1, statusVA, uint64(statusCode)) {
			return errEFAULT
		}
	}

	n := len(body)
	if uintptr(n) > bufLen {
		n = int(bufLen)
	}
	if n > 0 {
		if !copyToUser(p.rootL1, bufVA, body[:n]) {
			return errEFAULT
		}
	}
	return uint64(n)
}

func sysDNSResolve(p *userProc, hostVA, ipOutVA uintptr) uint64 {
	host, errno := copyCStringFromUser(p.rootL1, hostVA, maxUserPathLen)
	if errno != 0 {
		return errno
	}
	if !validateUserWritable(p.rootL1, ipOutVA, 4) {
		return errEFAULT
	}

	ip, err := net.ResolveDNS(host)
	if err != nil {
		return errENETUNREACH
	}
	if !copyToUser(p.rootL1, ipOutVA, ip[:]) {
		return errEFAULT
	}
	return 0
}
