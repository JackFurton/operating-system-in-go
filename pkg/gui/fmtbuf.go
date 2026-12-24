package gui

// fmtBuf is a stack-allocated byte buffer for zero-heap-allocation formatting
// on TinyGo's leaking GC.
type fmtBuf struct {
	data [160]byte
	n    int
}

func (b *fmtBuf) reset() {
	b.n = 0
}

func (b *fmtBuf) bytes() []byte {
	return b.data[:b.n]
}

func (b *fmtBuf) ch(c byte) {
	if b.n < len(b.data) {
		b.data[b.n] = c
		b.n++
	}
}

func (b *fmtBuf) str(s string) {
	for i := 0; i < len(s) && b.n < len(b.data); i++ {
		b.data[b.n] = s[i]
		b.n++
	}
}

func (b *fmtBuf) raw(p []byte) {
	for i := 0; i < len(p) && b.n < len(b.data); i++ {
		b.data[b.n] = p[i]
		b.n++
	}
}

func (b *fmtBuf) u64(v uint64) {
	if v == 0 {
		b.ch('0')
		return
	}
	var tmp [24]byte
	i := len(tmp)
	for v > 0 {
		i--
		tmp[i] = byte('0' + v%10)
		v /= 10
	}
	for ; i < len(tmp); i++ {
		b.ch(tmp[i])
	}
}

func (b *fmtBuf) twoDigit(v uint64) {
	b.ch(byte('0' + (v/10)%10))
	b.ch(byte('0' + v%10))
}

func (b *fmtBuf) padTo(width int) {
	for b.n < width && b.n < len(b.data) {
		b.data[b.n] = ' '
		b.n++
	}
}

func (b *fmtBuf) strTrunc(s string, maxLen int) {
	limit := len(s)
	if limit > maxLen {
		limit = maxLen
	}
	for i := 0; i < limit && b.n < len(b.data); i++ {
		b.data[b.n] = s[i]
		b.n++
	}
}

func (b *fmtBuf) rawTrunc(p []byte, maxLen int) {
	limit := len(p)
	if limit > maxLen {
		limit = maxLen
	}
	for i := 0; i < limit && b.n < len(b.data); i++ {
		b.data[b.n] = p[i]
		b.n++
	}
}
