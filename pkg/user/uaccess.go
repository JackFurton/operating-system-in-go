package user

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/mm"
)

const maxUserPathLen = 256

func validateUserReadable(rootL1, userVA, length uintptr) bool {
	if length == 0 {
		return true
	}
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

func validateUserWritable(rootL1, userVA, length uintptr) bool {
	if length == 0 {
		return true
	}
	if userVA < UserBaseVA || userVA >= UserLimitVA || length > UserLimitVA-userVA {
		return false
	}
	end := userVA + length
	for va := userVA &^ (mm.PageSize - 1); va < end; va += mm.PageSize {
		_, attrs, ok := mm.TranslateIn(rootL1, va)
		if !ok || (attrs&mm.AttrAPUserBit) == 0 || (attrs&mm.AttrAPROBit) != 0 {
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

// copyCStringFromUser safely walks the process's TTBR0 page table byte-by-byte
// (chunked by page) until a NUL byte or maxLen is reached. Never dereferences
// user virtual addresses directly from EL1.
func copyCStringFromUser(rootL1, userVA uintptr, maxLen int) (string, uint64) {
	if maxLen <= 0 {
		return "", errEINVAL
	}
	if userVA < UserBaseVA || userVA >= UserLimitVA {
		return "", errEFAULT
	}
	var stackBuf [512]byte
	var buf []byte
	if maxLen <= len(stackBuf) {
		buf = stackBuf[:maxLen]
	} else {
		buf = make([]byte, maxLen)
	}

	off := 0
	for off < maxLen {
		va := userVA + uintptr(off)
		if va < UserBaseVA || va >= UserLimitVA {
			return "", errEFAULT
		}
		pa, attrs, ok := mm.TranslateIn(rootL1, va)
		if !ok || (attrs&mm.AttrAPUserBit) == 0 {
			return "", errEFAULT
		}
		pageRem := int(mm.PageSize - (va & (mm.PageSize - 1)))
		chunk := maxLen - off
		if chunk > pageRem {
			chunk = pageRem
		}
		src := unsafe.Slice((*byte)(unsafe.Pointer(pa)), chunk)
		for i := 0; i < chunk; i++ {
			b := src[i]
			if b == 0 {
				return string(buf[:off+i]), 0
			}
			buf[off+i] = b
		}
		off += chunk
	}
	return "", errENAMETOOLONG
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

func readUserU64(rootL1, srcVA uintptr) (uint64, bool) {
	var buf [8]byte
	if !copyFromUser(rootL1, srcVA, buf[:]) {
		return 0, false
	}
	return getU64(buf[:]), true
}

func writeUserU64(rootL1, dstVA uintptr, val uint64) bool {
	var buf [8]byte
	putU64(buf[:], val)
	return copyToUser(rootL1, dstVA, buf[:])
}

func readUserI32(rootL1, srcVA uintptr) (int32, bool) {
	var buf [4]byte
	if !copyFromUser(rootL1, srcVA, buf[:]) {
		return 0, false
	}
	return int32(getU32(buf[:])), true
}

func writeUserI32(rootL1, dstVA uintptr, val int32) bool {
	var buf [4]byte
	putU32(buf[:], uint32(val))
	return copyToUser(rootL1, dstVA, buf[:])
}

func putU32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func putU64(b []byte, v uint64) {
	putU32(b[0:4], uint32(v))
	putU32(b[4:8], uint32(v>>32))
}
