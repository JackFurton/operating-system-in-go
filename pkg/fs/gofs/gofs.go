// Package gofs implements GoOS's persistent on-disk filesystem ("GoFS v2").
//
// On-disk layout (Block size = 4096 bytes = 8 x 512-byte sectors):
//   Block 0       : Superblock (magic "GOOSFS02", version=2, totalBlocks, maxInodes, ...)
//   Blocks 1..16  : Inode table (256 inodes x 256 bytes each = 64 KiB)
//   Block 17      : Data block allocation bitmap (tracks up to 32,768 blocks = 128 MiB)
//   Blocks 18..N  : Data & single-indirect blocks
//                   Each inode holds 16 direct blocks (64 KiB) + 1 single-indirect block
//                   (1024 x 4 KiB = 4 MiB), for a max file size of 4,259,840 bytes (> 4 MiB).
package gofs

import (
	"io"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	BlockSize       = 4096
	SectorsPerBlock = BlockSize / 512

	SuperBlockNum  = 0
	InodeStartBlk  = 1
	InodeBlocks    = 16
	BitmapBlockNum = 17
	DataStartBlk   = 18

	MaxInodes        = 256
	InodeSize        = 256
	InodesPerBlock   = BlockSize / InodeSize
	MaxNameLen       = 63
	MaxDirectBlocks  = 16
	PointersPerBlock = BlockSize / 4 // 1024 uint32 block pointers
	MaxFileBlocks    = MaxDirectBlocks + PointersPerBlock
	MaxFileSize      = MaxFileBlocks * BlockSize // 4,259,840 bytes (4 MiB + 64 KiB)

	magicStr = "GOOSFS02"
	version  = uint32(2)

	cacheSlots = 64 // 64 x 4 KiB = 256 KiB PMM-backed LRU block cache
)

const (
	inodeFree uint8 = 0
	inodeFile uint8 = 1
	inodeDir  uint8 = 2
)

type inode struct {
	typ      uint8
	parent   uint16
	size     uint32
	name     string
	mtime    uint64
	ctime    uint64
	indirect uint32
	blocks   [MaxDirectBlocks]uint32
}

type fsMutex struct {
	spin   ksync.SpinLock
	locked bool
}

func (m *fsMutex) Lock() {
	for {
		m.spin.Lock()
		if !m.locked {
			m.locked = true
			m.spin.Unlock()
			return
		}
		m.spin.Unlock()
		sched.Yield()
	}
}

func (m *fsMutex) Unlock() {
	m.spin.Lock()
	m.locked = false
	m.spin.Unlock()
}

type cacheSlot struct {
	blk     uint32
	valid   bool
	dirty   bool
	lastUse uint64
	page    uintptr // 4 KiB PMM page
}

// FS is an active mounted GoFS v2 instance backed by a vfs.BlockStore.
type FS struct {
	mu          fsMutex
	dev         vfs.BlockStore
	blk4k       vfs.BlockStore4K // optional single-request 4 KiB block I/O
	flusher     vfs.Flusher      // optional disk barrier flush
	totalBlocks uint32
	inodes      [MaxInodes]inode
	bitmap      [BlockSize]byte
	formatted   bool

	// Dirty metadata tracking for minimal writeback.
	dirtyInodeBlks [InodeBlocks]bool
	dirtyBitmap    bool

	// PMM-backed fixed LRU block cache (zero Go-heap churn).
	cache      [cacheSlots]cacheSlot
	cacheCount int
	cacheTick  uint64
	cacheHits  uint64
	cacheMiss  uint64

	// PMM scratch buffers used under fs.mu to avoid Go heap allocations.
	scratchA uintptr
	scratchB uintptr
}

// Mount reads the superblock from dev. If no valid GoFS v2 signature is found,
// it formats dev cleanly and populates starter files (/README.txt, /etc/motd).
func Mount(dev vfs.BlockStore) (*FS, bool, error) {
	totalBlocks := uint32(dev.Sectors() / SectorsPerBlock)
	if totalBlocks < DataStartBlk+16 {
		return nil, false, vfs.ErrNoSpace
	}

	fs := &FS{
		dev:         dev,
		totalBlocks: totalBlocks,
	}
	if b4, ok := dev.(vfs.BlockStore4K); ok {
		fs.blk4k = b4
	}
	if fl, ok := dev.(vfs.Flusher); ok {
		fs.flusher = fl
	}

	// Allocate PMM pages for LRU block cache + scratch buffers (zero Go-heap leaks).
	for i := 0; i < cacheSlots; i++ {
		if pg, ok := mm.AllocPage(); ok {
			fs.cache[fs.cacheCount].page = pg
			fs.cacheCount++
		} else {
			break
		}
	}
	if pg, ok := mm.AllocPage(); ok {
		fs.scratchA = pg
	}
	if pg, ok := mm.AllocPage(); ok {
		fs.scratchB = pg
	}

	cleanupPages := func() {
		for i := 0; i < fs.cacheCount; i++ {
			if fs.cache[i].page != 0 {
				mm.FreePage(fs.cache[i].page)
				fs.cache[i].page = 0
			}
		}
		fs.cacheCount = 0
		if fs.scratchA != 0 {
			mm.FreePage(fs.scratchA)
			fs.scratchA = 0
		}
		if fs.scratchB != 0 {
			mm.FreePage(fs.scratchB)
			fs.scratchB = 0
		}
	}

	var sb [BlockSize]byte
	if !fs.readBlockRaw(SuperBlockNum, sb[:]) {
		cleanupPages()
		return nil, false, vfs.ErrIO
	}

	if string(sb[0:8]) == magicStr && getU32(sb[8:12]) == version {
		if err := fs.loadMetadataLocked(); err != nil {
			cleanupPages()
			return nil, false, err
		}
		return fs, false, nil
	}

	// Blank or older disk: format fresh GoFS v2!
	if err := fs.formatLocked(); err != nil {
		cleanupPages()
		return nil, false, err
	}
	fs.formatted = true
	return fs, true, nil
}

// Name returns the filesystem name.
func (fs *FS) Name() string { return "gofs" }

// CacheStats returns PMM block cache hit and miss counters.
func (fs *FS) CacheStats() (hits, misses uint64) {
	fs.mu.Lock()
	h, m := fs.cacheHits, fs.cacheMiss
	fs.mu.Unlock()
	return h, m
}

func nowMs() uint64 {
	return timer.UptimeMs()
}

func (fs *FS) scratchSliceA() []byte {
	if fs.scratchA != 0 {
		return unsafe.Slice((*byte)(unsafe.Pointer(fs.scratchA)), BlockSize)
	}
	return make([]byte, BlockSize)
}

func (fs *FS) scratchSliceB() []byte {
	if fs.scratchB != 0 {
		return unsafe.Slice((*byte)(unsafe.Pointer(fs.scratchB)), BlockSize)
	}
	return make([]byte, BlockSize)
}

func (fs *FS) markInodeDirty(idx int) {
	b := idx / InodesPerBlock
	if b >= 0 && b < InodeBlocks {
		fs.dirtyInodeBlks[b] = true
	}
}

func (fs *FS) formatLocked() error {
	for i := range fs.inodes {
		fs.inodes[i] = inode{}
	}
	for i := range fs.bitmap {
		fs.bitmap[i] = 0
	}
	for i := 0; i < fs.cacheCount; i++ {
		fs.cache[i].valid = false
		fs.cache[i].dirty = false
	}

	// Mark metadata blocks 0..DataStartBlk-1 as used in bitmap.
	for b := uint32(0); b < DataStartBlk; b++ {
		fs.setBlockUsedLocked(b, true)
	}

	now := nowMs()
	// Inode 0 is root directory "/".
	fs.inodes[0] = inode{
		typ:    inodeDir,
		parent: 0,
		name:   "/",
		ctime:  now,
		mtime:  now,
	}
	for b := 0; b < InodeBlocks; b++ {
		fs.dirtyInodeBlks[b] = true
	}
	fs.dirtyBitmap = true

	if err := fs.flushSuperblockLocked(); err != nil {
		return err
	}
	if err := fs.flushAllLocked(); err != nil {
		return err
	}

	// Seed welcome files on a freshly formatted disk.
	_ = fs.writeFileLocked("/README.txt", []byte(
		"Welcome to GoOS!\n"+
			"This file lives on a real VirtIO block disk formatted with GoFS v2.\n"+
			"Try creating or editing files with `write`, `cat`, `mv`, `cp`, or pipes, then reboot!\n",
	))
	_ = fs.mkdirLocked("/etc")
	_ = fs.writeFileLocked("/etc/motd", []byte(
		"GoOS AArch64: Bare-Metal Operating System in Go\n"+
			"Type `help` for commands or `gui` for the graphical desktop!\n",
	))
	return nil
}

func (fs *FS) flushSuperblockLocked() error {
	sb := fs.scratchSliceA()
	for i := range sb {
		sb[i] = 0
	}
	copy(sb[0:8], magicStr)
	putU32(sb[8:12], version)
	putU32(sb[12:16], fs.totalBlocks)
	putU32(sb[16:20], MaxInodes)
	putU32(sb[20:24], InodeStartBlk)
	putU32(sb[24:28], InodeBlocks)
	putU32(sb[28:32], BitmapBlockNum)
	putU32(sb[32:36], DataStartBlk)
	if !fs.writeBlockRaw(SuperBlockNum, sb) {
		return vfs.ErrIO
	}
	return nil
}

func (fs *FS) loadMetadataLocked() error {
	blk := fs.scratchSliceA()
	for b := 0; b < InodeBlocks; b++ {
		if !fs.readBlockRaw(uint32(InodeStartBlk+b), blk) {
			return vfs.ErrIO
		}
		for slot := 0; slot < InodesPerBlock; slot++ {
			idx := b*InodesPerBlock + slot
			if idx >= MaxInodes {
				break
			}
			off := slot * InodeSize
			raw := blk[off : off+InodeSize]
			in := inode{
				typ:      raw[0],
				parent:   getU16(raw[2:4]),
				size:     getU32(raw[4:8]),
				mtime:    getU64(raw[72:80]),
				ctime:    getU64(raw[80:88]),
				indirect: getU32(raw[88:92]),
			}
			nameLen := int(raw[1])
			if nameLen > MaxNameLen {
				nameLen = MaxNameLen
			}
			if in.typ != inodeFree {
				in.name = string(raw[8 : 8+nameLen])
			}
			for j := 0; j < MaxDirectBlocks; j++ {
				in.blocks[j] = getU32(raw[128+j*4 : 132+j*4])
			}
			fs.inodes[idx] = in
		}
		fs.dirtyInodeBlks[b] = false
	}
	if !fs.readBlockRaw(BitmapBlockNum, fs.bitmap[:]) {
		return vfs.ErrIO
	}
	fs.dirtyBitmap = false
	return nil
}

// flushAllLocked writes back only dirty cached data blocks, dirty inode blocks,
// dirty bitmap block, and issues a VirtIO device flush barrier.
func (fs *FS) flushAllLocked() error {
	// 1. Flush dirty cached data/indirect blocks first so metadata never points to unwritten blocks.
	for i := 0; i < fs.cacheCount; i++ {
		if fs.cache[i].valid && fs.cache[i].dirty {
			src := unsafe.Slice((*byte)(unsafe.Pointer(fs.cache[i].page)), BlockSize)
			if !fs.writeBlockRaw(fs.cache[i].blk, src) {
				return vfs.ErrIO
			}
			fs.cache[i].dirty = false
		}
	}

	// 2. Flush only dirty inode blocks.
	blk := fs.scratchSliceA()
	for b := 0; b < InodeBlocks; b++ {
		if !fs.dirtyInodeBlks[b] {
			continue
		}
		for i := range blk {
			blk[i] = 0
		}
		for slot := 0; slot < InodesPerBlock; slot++ {
			idx := b*InodesPerBlock + slot
			if idx >= MaxInodes {
				break
			}
			in := &fs.inodes[idx]
			off := slot * InodeSize
			raw := blk[off : off+InodeSize]
			raw[0] = in.typ
			nLen := len(in.name)
			if nLen > MaxNameLen {
				nLen = MaxNameLen
			}
			raw[1] = byte(nLen)
			putU16(raw[2:4], in.parent)
			putU32(raw[4:8], in.size)
			copy(raw[8:8+nLen], in.name[:nLen])
			putU64(raw[72:80], in.mtime)
			putU64(raw[80:88], in.ctime)
			putU32(raw[88:92], in.indirect)
			for j := 0; j < MaxDirectBlocks; j++ {
				putU32(raw[128+j*4:132+j*4], in.blocks[j])
			}
		}
		if !fs.writeBlockRaw(uint32(InodeStartBlk+b), blk) {
			return vfs.ErrIO
		}
		fs.dirtyInodeBlks[b] = false
	}

	// 3. Flush bitmap if dirty.
	if fs.dirtyBitmap {
		if !fs.writeBlockRaw(BitmapBlockNum, fs.bitmap[:]) {
			return vfs.ErrIO
		}
		fs.dirtyBitmap = false
	}

	// 4. Device flush barrier.
	if fs.flusher != nil {
		if !fs.flusher.Flush() {
			return vfs.ErrIO
		}
	}
	return nil
}

// --- Raw and PMM-LRU Cached Block I/O ---

func (fs *FS) readBlockRaw(blk uint32, dst []byte) bool {
	if fs.blk4k != nil {
		return fs.blk4k.ReadBlock4K(uint64(blk), dst)
	}
	baseLBA := uint64(blk) * SectorsPerBlock
	for s := 0; s < SectorsPerBlock; s++ {
		if !fs.dev.ReadSector(baseLBA+uint64(s), dst[s*512:(s+1)*512]) {
			return false
		}
	}
	return true
}

func (fs *FS) writeBlockRaw(blk uint32, src []byte) bool {
	if fs.blk4k != nil {
		return fs.blk4k.WriteBlock4K(uint64(blk), src)
	}
	baseLBA := uint64(blk) * SectorsPerBlock
	for s := 0; s < SectorsPerBlock; s++ {
		if !fs.dev.WriteSector(baseLBA+uint64(s), src[s*512:(s+1)*512]) {
			return false
		}
	}
	return true
}

func (fs *FS) findOrAllocCacheSlotLocked(blk uint32, loadIfMiss bool) (int, bool) {
	if fs.cacheCount == 0 {
		return -1, true
	}
	fs.cacheTick++
	for i := 0; i < fs.cacheCount; i++ {
		if fs.cache[i].valid && fs.cache[i].blk == blk {
			fs.cache[i].lastUse = fs.cacheTick
			fs.cacheHits++
			return i, true
		}
	}
	fs.cacheMiss++

	// Pick an unused slot, or evict the least-recently-used slot.
	victim := -1
	for i := 0; i < fs.cacheCount; i++ {
		if !fs.cache[i].valid {
			victim = i
			break
		}
		if victim < 0 || fs.cache[i].lastUse < fs.cache[victim].lastUse {
			victim = i
		}
	}

	slot := &fs.cache[victim]
	if slot.valid && slot.dirty {
		src := unsafe.Slice((*byte)(unsafe.Pointer(slot.page)), BlockSize)
		if !fs.writeBlockRaw(slot.blk, src) {
			return -1, false
		}
		slot.dirty = false
	}

	buf := unsafe.Slice((*byte)(unsafe.Pointer(slot.page)), BlockSize)
	if loadIfMiss {
		if !fs.readBlockRaw(blk, buf) {
			slot.valid = false
			return -1, false
		}
	}
	slot.blk = blk
	slot.valid = true
	slot.dirty = false
	slot.lastUse = fs.cacheTick
	return victim, true
}

func (fs *FS) readBlockCachedLocked(blk uint32, dst []byte) bool {
	if fs.cacheCount == 0 {
		return fs.readBlockRaw(blk, dst)
	}
	idx, ok := fs.findOrAllocCacheSlotLocked(blk, true)
	if !ok {
		return false
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(fs.cache[idx].page)), BlockSize)
	copy(dst[:BlockSize], src)
	return true
}

func (fs *FS) writeBlockCachedLocked(blk uint32, src []byte) bool {
	if fs.cacheCount == 0 {
		return fs.writeBlockRaw(blk, src)
	}
	idx, ok := fs.findOrAllocCacheSlotLocked(blk, false)
	if !ok {
		return false
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(fs.cache[idx].page)), BlockSize)
	copy(dst, src[:BlockSize])
	fs.cache[idx].dirty = true
	return true
}

func (fs *FS) invalidateCacheBlockLocked(blk uint32) {
	for i := 0; i < fs.cacheCount; i++ {
		if fs.cache[i].valid && fs.cache[i].blk == blk {
			fs.cache[i].valid = false
			fs.cache[i].dirty = false
			return
		}
	}
}

// --- Bitmap & Block Pointer Helpers ---

func (fs *FS) isBlockUsedLocked(blk uint32) bool {
	if blk/8 >= BlockSize {
		return true
	}
	return (fs.bitmap[blk/8] & (1 << (blk % 8))) != 0
}

func (fs *FS) setBlockUsedLocked(blk uint32, used bool) {
	if blk/8 >= BlockSize {
		return
	}
	if used {
		fs.bitmap[blk/8] |= 1 << (blk % 8)
	} else {
		fs.bitmap[blk/8] &^= 1 << (blk % 8)
	}
	fs.dirtyBitmap = true
}

func (fs *FS) allocDataBlockLocked() (uint32, bool) {
	maxBlk := fs.totalBlocks
	if maxBlk > BlockSize*8 {
		maxBlk = BlockSize * 8
	}
	for b := uint32(DataStartBlk); b < maxBlk; b++ {
		if !fs.isBlockUsedLocked(b) {
			fs.setBlockUsedLocked(b, true)
			return b, true
		}
	}
	return 0, false
}

func (fs *FS) freeBlockListLocked(direct [MaxDirectBlocks]uint32, indirect uint32) {
	for i := 0; i < MaxDirectBlocks; i++ {
		if direct[i] != 0 {
			fs.invalidateCacheBlockLocked(direct[i])
			fs.setBlockUsedLocked(direct[i], false)
		}
	}
	if indirect != 0 {
		indBuf := fs.scratchSliceA()
		if fs.readBlockCachedLocked(indirect, indBuf) {
			for j := 0; j < PointersPerBlock; j++ {
				b := getU32(indBuf[j*4 : j*4+4])
				if b != 0 {
					fs.invalidateCacheBlockLocked(b)
					fs.setBlockUsedLocked(b, false)
				}
			}
		}
		fs.invalidateCacheBlockLocked(indirect)
		fs.setBlockUsedLocked(indirect, false)
	}
}

func (fs *FS) freeInodeBlocksLocked(in *inode) {
	oldDirect := in.blocks
	oldIndirect := in.indirect
	for i := range in.blocks {
		in.blocks[i] = 0
	}
	in.indirect = 0
	fs.freeBlockListLocked(oldDirect, oldIndirect)
}

// getFileBlockLocked returns the physical block for logical block index (0..MaxFileBlocks-1).
func (fs *FS) getFileBlockLocked(in *inode, logical int) (uint32, bool) {
	if logical < 0 || logical >= MaxFileBlocks {
		return 0, false
	}
	if logical < MaxDirectBlocks {
		return in.blocks[logical], true
	}
	if in.indirect == 0 {
		return 0, true
	}
	indBuf := fs.scratchSliceB()
	if !fs.readBlockCachedLocked(in.indirect, indBuf) {
		return 0, false
	}
	off := (logical - MaxDirectBlocks) * 4
	return getU32(indBuf[off : off+4]), true
}

// setFileBlockLocked assigns physical block physBlk to logical block index on inode in.
func (fs *FS) setFileBlockLocked(in *inode, logical int, physBlk uint32) error {
	if logical < 0 || logical >= MaxFileBlocks {
		return vfs.ErrNoSpace
	}
	if logical < MaxDirectBlocks {
		in.blocks[logical] = physBlk
		return nil
	}
	indBuf := fs.scratchSliceB()
	indBlk := in.indirect
	newlyAlloc := false
	if indBlk == 0 {
		var ok bool
		indBlk, ok = fs.allocDataBlockLocked()
		if !ok {
			return vfs.ErrNoSpace
		}
		for i := range indBuf {
			indBuf[i] = 0
		}
		newlyAlloc = true
	} else {
		if !fs.readBlockCachedLocked(indBlk, indBuf) {
			return vfs.ErrIO
		}
	}
	off := (logical - MaxDirectBlocks) * 4
	putU32(indBuf[off:off+4], physBlk)
	if !fs.writeBlockCachedLocked(indBlk, indBuf) {
		if newlyAlloc {
			fs.invalidateCacheBlockLocked(indBlk)
			fs.setBlockUsedLocked(indBlk, false)
		}
		return vfs.ErrIO
	}
	if newlyAlloc {
		in.indirect = indBlk
	}
	return nil
}

// --- Path & Inode Lookup Helpers ---

func splitParentBase(path string) (string, string) {
	clean := vfs.CleanPath(path)
	if clean == "/" {
		return "/", ""
	}
	lastSlash := 0
	for i := 0; i < len(clean); i++ {
		if clean[i] == '/' {
			lastSlash = i
		}
	}
	if lastSlash == 0 {
		return "/", clean[1:]
	}
	return clean[:lastSlash], clean[lastSlash+1:]
}

func (fs *FS) lookupLocked(path string) (int, error) {
	clean := vfs.CleanPath(path)
	if clean == "/" {
		return 0, nil
	}
	cur := 0
	i := 1
	for i < len(clean) {
		start := i
		for i < len(clean) && clean[i] != '/' {
			i++
		}
		seg := clean[start:i]
		if i < len(clean) && clean[i] == '/' {
			i++
		}
		if fs.inodes[cur].typ != inodeDir {
			return -1, vfs.ErrNotDir
		}
		found := -1
		for idx := 1; idx < MaxInodes; idx++ {
			if fs.inodes[idx].typ != inodeFree && int(fs.inodes[idx].parent) == cur && fs.inodes[idx].name == seg {
				found = idx
				break
			}
		}
		if found < 0 {
			return -1, vfs.ErrNotFound
		}
		cur = found
	}
	return cur, nil
}

func (fs *FS) allocInodeLocked() (int, bool) {
	for i := 1; i < MaxInodes; i++ {
		if fs.inodes[i].typ == inodeFree {
			return i, true
		}
	}
	return -1, false
}

func (fs *FS) isDirEmptyLocked(dirIdx int) bool {
	for i := 1; i < MaxInodes; i++ {
		if fs.inodes[i].typ != inodeFree && int(fs.inodes[i].parent) == dirIdx {
			return false
		}
	}
	return true
}

// --- Exported vfs.Filesystem, vfs.Renamer, vfs.Opener, vfs.Syncer Methods ---

// List returns all entries in directory path.
func (fs *FS) List(path string) ([]vfs.Entry, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	idx, err := fs.lookupLocked(path)
	if err != nil {
		return nil, err
	}
	if fs.inodes[idx].typ != inodeDir {
		return nil, vfs.ErrNotDir
	}
	var out []vfs.Entry
	for i := 1; i < MaxInodes; i++ {
		in := &fs.inodes[i]
		if in.typ != inodeFree && int(in.parent) == idx {
			et := vfs.TypeFile
			if in.typ == inodeDir {
				et = vfs.TypeDir
			}
			out = append(out, vfs.Entry{
				Name:    in.name,
				Type:    et,
				Size:    in.size,
				ModTime: in.mtime,
			})
		}
	}
	return out, nil
}

// Stat returns metadata for path.
func (fs *FS) Stat(path string) (vfs.Entry, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	idx, err := fs.lookupLocked(path)
	if err != nil {
		return vfs.Entry{}, err
	}
	in := &fs.inodes[idx]
	et := vfs.TypeFile
	if in.typ == inodeDir {
		et = vfs.TypeDir
	}
	return vfs.Entry{Name: in.name, Type: et, Size: in.size, ModTime: in.mtime}, nil
}

// ReadFile loads an entire regular file from disk (using PMM LRU cache).
func (fs *FS) ReadFile(path string) ([]byte, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	idx, err := fs.lookupLocked(path)
	if err != nil {
		return nil, err
	}
	in := &fs.inodes[idx]
	if in.typ == inodeDir {
		return nil, vfs.ErrIsDir
	}
	out := make([]byte, in.size)
	if in.size == 0 {
		return out, nil
	}
	blk := fs.scratchSliceA()
	rem := int(in.size)
	off := 0
	numBlks := (int(in.size) + BlockSize - 1) / BlockSize
	for b := 0; b < numBlks && rem > 0; b++ {
		phys, ok := fs.getFileBlockLocked(in, b)
		if !ok {
			return nil, vfs.ErrIO
		}
		n := BlockSize
		if rem < n {
			n = rem
		}
		if phys == 0 {
			for i := 0; i < n; i++ {
				out[off+i] = 0
			}
		} else {
			if !fs.readBlockCachedLocked(phys, blk) {
				return nil, vfs.ErrIO
			}
			copy(out[off:off+n], blk[:n])
		}
		off += n
		rem -= n
	}
	return out, nil
}

// WriteFile creates or overwrites a regular file using safe write-before-free
// so allocation failure never destroys existing file data.
func (fs *FS) WriteFile(path string, data []byte) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.writeFileLocked(path, data)
}

func (fs *FS) writeFileLocked(path string, data []byte) error {
	if len(data) > MaxFileSize {
		return vfs.ErrNoSpace
	}
	parentPath, base := splitParentBase(path)
	if base == "" || len(base) > MaxNameLen {
		return vfs.ErrInvalidPath
	}
	parentIdx, err := fs.lookupLocked(parentPath)
	if err != nil {
		return err
	}
	if fs.inodes[parentIdx].typ != inodeDir {
		return vfs.ErrNotDir
	}

	idx, lookupErr := fs.lookupLocked(path)
	existing := lookupErr == nil
	if existing {
		if fs.inodes[idx].typ == inodeDir {
			return vfs.ErrIsDir
		}
	} else {
		var ok bool
		idx, ok = fs.allocInodeLocked()
		if !ok {
			return vfs.ErrNoSpace
		}
	}

	// Stage all new blocks BEFORE freeing the old file's blocks.
	numBlks := (len(data) + BlockSize - 1) / BlockSize
	var newDirect [MaxDirectBlocks]uint32
	var newIndirect uint32
	indBuf := fs.scratchSliceB()
	if numBlks > MaxDirectBlocks {
		indBlk, ok := fs.allocDataBlockLocked()
		if !ok {
			return vfs.ErrNoSpace
		}
		newIndirect = indBlk
		for i := range indBuf {
			indBuf[i] = 0
		}
	}

	rollbackNew := func() {
		for i := 0; i < MaxDirectBlocks; i++ {
			if newDirect[i] != 0 {
				fs.invalidateCacheBlockLocked(newDirect[i])
				fs.setBlockUsedLocked(newDirect[i], false)
			}
		}
		if newIndirect != 0 {
			for j := 0; j < PointersPerBlock; j++ {
				b := getU32(indBuf[j*4 : j*4+4])
				if b != 0 {
					fs.invalidateCacheBlockLocked(b)
					fs.setBlockUsedLocked(b, false)
				}
			}
			fs.invalidateCacheBlockLocked(newIndirect)
			fs.setBlockUsedLocked(newIndirect, false)
		}
	}

	blk := fs.scratchSliceA()
	for b := 0; b < numBlks; b++ {
		blkNum, ok := fs.allocDataBlockLocked()
		if !ok {
			rollbackNew()
			return vfs.ErrNoSpace
		}
		if b < MaxDirectBlocks {
			newDirect[b] = blkNum
		} else {
			off := (b - MaxDirectBlocks) * 4
			putU32(indBuf[off:off+4], blkNum)
		}

		start := b * BlockSize
		end := start + BlockSize
		if end > len(data) {
			end = len(data)
		}
		n := end - start
		copy(blk[:n], data[start:end])
		for i := n; i < BlockSize; i++ {
			blk[i] = 0
		}
		if !fs.writeBlockCachedLocked(blkNum, blk) {
			rollbackNew()
			return vfs.ErrIO
		}
	}

	if newIndirect != 0 {
		if !fs.writeBlockCachedLocked(newIndirect, indBuf) {
			rollbackNew()
			return vfs.ErrIO
		}
	}

	// Commit inode update, then free old blocks.
	now := nowMs()
	var oldDirect [MaxDirectBlocks]uint32
	var oldIndirect uint32
	if existing {
		oldDirect = fs.inodes[idx].blocks
		oldIndirect = fs.inodes[idx].indirect
	} else {
		fs.inodes[idx] = inode{
			typ:    inodeFile,
			parent: uint16(parentIdx),
			name:   base,
			ctime:  now,
		}
	}

	in := &fs.inodes[idx]
	in.blocks = newDirect
	in.indirect = newIndirect
	in.size = uint32(len(data))
	in.mtime = now
	fs.markInodeDirty(idx)

	if existing {
		fs.freeBlockListLocked(oldDirect, oldIndirect)
	}

	return fs.flushAllLocked()
}

// Mkdir creates a new directory at path.
func (fs *FS) Mkdir(path string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.mkdirLocked(path)
}

func (fs *FS) mkdirLocked(path string) error {
	parentPath, base := splitParentBase(path)
	if base == "" || len(base) > MaxNameLen {
		return vfs.ErrInvalidPath
	}
	parentIdx, err := fs.lookupLocked(parentPath)
	if err != nil {
		return err
	}
	if fs.inodes[parentIdx].typ != inodeDir {
		return vfs.ErrNotDir
	}
	if _, err := fs.lookupLocked(path); err == nil {
		return vfs.ErrExists
	}
	idx, ok := fs.allocInodeLocked()
	if !ok {
		return vfs.ErrNoSpace
	}
	now := nowMs()
	fs.inodes[idx] = inode{
		typ:    inodeDir,
		parent: uint16(parentIdx),
		name:   base,
		ctime:  now,
		mtime:  now,
	}
	fs.markInodeDirty(idx)
	return fs.flushAllLocked()
}

// Remove deletes a file or empty directory and persists metadata to disk.
func (fs *FS) Remove(path string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	idx, err := fs.lookupLocked(path)
	if err != nil {
		return err
	}
	if idx == 0 {
		return vfs.ErrInvalidPath
	}
	if fs.inodes[idx].typ == inodeDir && !fs.isDirEmptyLocked(idx) {
		return vfs.ErrNotEmpty
	}
	fs.freeInodeBlocksLocked(&fs.inodes[idx])
	fs.inodes[idx] = inode{}
	fs.markInodeDirty(idx)
	return fs.flushAllLocked()
}

// Rename atomically renames or moves oldPath to newPath within GoFS.
func (fs *FS) Rename(oldPath, newPath string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	oldClean := vfs.CleanPath(oldPath)
	newClean := vfs.CleanPath(newPath)

	oldIdx, err := fs.lookupLocked(oldClean)
	if err != nil {
		return err
	}
	if oldClean == newClean {
		return nil
	}
	if oldIdx == 0 {
		return vfs.ErrInvalidPath
	}

	newParentPath, newBase := splitParentBase(newClean)
	if newBase == "" || len(newBase) > MaxNameLen {
		return vfs.ErrInvalidPath
	}
	newParentIdx, err := fs.lookupLocked(newParentPath)
	if err != nil {
		return err
	}
	if fs.inodes[newParentIdx].typ != inodeDir {
		return vfs.ErrNotDir
	}

	// Prevent moving a directory into one of its own descendants.
	if fs.inodes[oldIdx].typ == inodeDir {
		cur := newParentIdx
		for {
			if cur == oldIdx {
				return vfs.ErrInvalid
			}
			if cur == 0 {
				break
			}
			cur = int(fs.inodes[cur].parent)
		}
	}

	// If destination exists, validate compatibility and replace it.
	if dstIdx, err := fs.lookupLocked(newClean); err == nil {
		if dstIdx == oldIdx {
			return nil
		}
		if fs.inodes[dstIdx].typ == inodeDir {
			if fs.inodes[oldIdx].typ != inodeDir {
				return vfs.ErrIsDir
			}
			if !fs.isDirEmptyLocked(dstIdx) {
				return vfs.ErrNotEmpty
			}
		} else if fs.inodes[oldIdx].typ == inodeDir {
			return vfs.ErrNotDir
		}
		fs.freeInodeBlocksLocked(&fs.inodes[dstIdx])
		fs.inodes[dstIdx] = inode{}
		fs.markInodeDirty(dstIdx)
	}

	fs.inodes[oldIdx].parent = uint16(newParentIdx)
	fs.inodes[oldIdx].name = newBase
	fs.inodes[oldIdx].mtime = nowMs()
	fs.markInodeDirty(oldIdx)
	return fs.flushAllLocked()
}

// Sync flushes all dirty data blocks and metadata to the underlying block device.
func (fs *FS) Sync() error {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.flushAllLocked()
}

// Open opens a streaming vfs.File handle backed directly by GoFS's PMM LRU block cache.
func (fs *FS) Open(path string, flags int) (vfs.File, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	acc := flags & vfs.O_ACCMOD
	writable := acc == vfs.O_WRONLY || acc == vfs.O_RDWR

	idx, err := fs.lookupLocked(path)
	dirty := false
	if err != nil {
		if !writable || flags&vfs.O_CREATE == 0 {
			return nil, err
		}
		parentPath, base := splitParentBase(path)
		if base == "" || len(base) > MaxNameLen {
			return nil, vfs.ErrInvalidPath
		}
		parentIdx, perr := fs.lookupLocked(parentPath)
		if perr != nil {
			return nil, perr
		}
		if fs.inodes[parentIdx].typ != inodeDir {
			return nil, vfs.ErrNotDir
		}
		var ok bool
		idx, ok = fs.allocInodeLocked()
		if !ok {
			return nil, vfs.ErrNoSpace
		}
		now := nowMs()
		fs.inodes[idx] = inode{
			typ:    inodeFile,
			parent: uint16(parentIdx),
			name:   base,
			ctime:  now,
			mtime:  now,
		}
		fs.markInodeDirty(idx)
		dirty = true
	} else {
		if fs.inodes[idx].typ == inodeDir {
			return nil, vfs.ErrIsDir
		}
		if writable && flags&vfs.O_TRUNC != 0 {
			fs.freeInodeBlocksLocked(&fs.inodes[idx])
			fs.inodes[idx].size = 0
			fs.inodes[idx].mtime = nowMs()
			fs.markInodeDirty(idx)
			dirty = true
		}
	}

	f := &gofsFile{
		fs:    fs,
		ino:   idx,
		flags: flags,
		dirty: dirty,
	}
	if flags&vfs.O_APPEND != 0 {
		f.pos = int64(fs.inodes[idx].size)
	}
	return f, nil
}

type gofsFile struct {
	fs     *FS
	ino    int
	pos    int64
	flags  int
	dirty  bool
	closed bool
}

func (f *gofsFile) Read(p []byte) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.closed {
		return 0, vfs.ErrClosed
	}
	if (f.flags & vfs.O_ACCMOD) == vfs.O_WRONLY {
		return 0, vfs.ErrInvalid
	}
	in := &f.fs.inodes[f.ino]
	if in.typ != inodeFile {
		return 0, vfs.ErrNotFound
	}
	if f.pos >= int64(in.size) {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	rem := int(int64(in.size) - f.pos)
	if rem > len(p) {
		rem = len(p)
	}
	blk := f.fs.scratchSliceA()
	readTotal := 0

	for readTotal < rem {
		logical := int(f.pos / BlockSize)
		blkOff := int(f.pos % BlockSize)
		chunk := BlockSize - blkOff
		if chunk > rem-readTotal {
			chunk = rem - readTotal
		}
		phys, ok := f.fs.getFileBlockLocked(in, logical)
		if !ok {
			return readTotal, vfs.ErrIO
		}
		if phys == 0 {
			for i := 0; i < chunk; i++ {
				p[readTotal+i] = 0
			}
		} else {
			if !f.fs.readBlockCachedLocked(phys, blk) {
				return readTotal, vfs.ErrIO
			}
			copy(p[readTotal:readTotal+chunk], blk[blkOff:blkOff+chunk])
		}
		f.pos += int64(chunk)
		readTotal += chunk
	}
	return readTotal, nil
}

func (f *gofsFile) Write(p []byte) (int, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.closed {
		return 0, vfs.ErrClosed
	}
	acc := f.flags & vfs.O_ACCMOD
	if acc != vfs.O_WRONLY && acc != vfs.O_RDWR {
		return 0, vfs.ErrReadOnly
	}
	in := &f.fs.inodes[f.ino]
	if in.typ != inodeFile {
		return 0, vfs.ErrNotFound
	}
	if f.flags&vfs.O_APPEND != 0 {
		f.pos = int64(in.size)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if f.pos > MaxFileSize || int64(len(p)) > MaxFileSize-f.pos {
		return 0, vfs.ErrNoSpace
	}

	blk := f.fs.scratchSliceA()
	written := 0
	for written < len(p) {
		logical := int(f.pos / BlockSize)
		blkOff := int(f.pos % BlockSize)
		chunk := BlockSize - blkOff
		if chunk > len(p)-written {
			chunk = len(p) - written
		}

		phys, ok := f.fs.getFileBlockLocked(in, logical)
		if !ok {
			return written, vfs.ErrIO
		}
		newlyAlloc := false
		if phys == 0 {
			var aok bool
			phys, aok = f.fs.allocDataBlockLocked()
			if !aok {
				return written, vfs.ErrNoSpace
			}
			newlyAlloc = true
			for i := range blk {
				blk[i] = 0
			}
		} else if blkOff != 0 || chunk < BlockSize {
			if !f.fs.readBlockCachedLocked(phys, blk) {
				return written, vfs.ErrIO
			}
		}

		copy(blk[blkOff:blkOff+chunk], p[written:written+chunk])
		if !f.fs.writeBlockCachedLocked(phys, blk) {
			if newlyAlloc {
				f.fs.invalidateCacheBlockLocked(phys)
				f.fs.setBlockUsedLocked(phys, false)
			}
			return written, vfs.ErrIO
		}
		if newlyAlloc {
			if err := f.fs.setFileBlockLocked(in, logical, phys); err != nil {
				f.fs.invalidateCacheBlockLocked(phys)
				f.fs.setBlockUsedLocked(phys, false)
				return written, err
			}
		}

		f.pos += int64(chunk)
		written += chunk
		if uint32(f.pos) > in.size {
			in.size = uint32(f.pos)
		}
		in.mtime = nowMs()
		f.fs.markInodeDirty(f.ino)
		f.dirty = true
	}
	return written, nil
}

func (f *gofsFile) Seek(offset int64, whence int) (int64, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.closed {
		return 0, vfs.ErrClosed
	}
	in := &f.fs.inodes[f.ino]
	var base int64
	switch whence {
	case vfs.SeekStart:
		base = 0
	case vfs.SeekCurrent:
		base = f.pos
	case vfs.SeekEnd:
		base = int64(in.size)
	default:
		return 0, vfs.ErrInvalid
	}
	next := base + offset
	if next < 0 {
		return 0, vfs.ErrInvalid
	}
	f.pos = next
	return next, nil
}

func (f *gofsFile) Stat() (vfs.FileInfo, error) {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.closed {
		return vfs.FileInfo{}, vfs.ErrClosed
	}
	in := &f.fs.inodes[f.ino]
	return vfs.FileInfo{
		Name:    in.name,
		Type:    vfs.TypeFile,
		Size:    in.size,
		ModTime: in.mtime,
	}, nil
}

func (f *gofsFile) Close() error {
	f.fs.mu.Lock()
	defer f.fs.mu.Unlock()

	if f.closed {
		return nil
	}
	f.closed = true
	if f.dirty {
		f.dirty = false
		return f.fs.flushAllLocked()
	}
	return nil
}

// --- RamDisk fallback ---

// RamDisk is an in-memory fallback BlockStore when QEMU boots without a disk image.
type RamDisk struct {
	data []byte
}

// NewRamDisk allocates an in-memory block store of numSectors 512-byte sectors.
func NewRamDisk(numSectors uint64) *RamDisk {
	return &RamDisk{data: make([]byte, numSectors*512)}
}

func (r *RamDisk) Sectors() uint64 { return uint64(len(r.data) / 512) }

func (r *RamDisk) ReadSector(lba uint64, buf []byte) bool {
	off := lba * 512
	if int(off)+512 > len(r.data) || len(buf) < 512 {
		return false
	}
	copy(buf[:512], r.data[off:off+512])
	return true
}

func (r *RamDisk) WriteSector(lba uint64, buf []byte) bool {
	off := lba * 512
	if int(off)+512 > len(r.data) || len(buf) < 512 {
		return false
	}
	copy(r.data[off:off+512], buf[:512])
	return true
}

func (r *RamDisk) ReadBlock4K(blockNum uint64, buf []byte) bool {
	off := blockNum * BlockSize
	if int(off)+BlockSize > len(r.data) || len(buf) < BlockSize {
		return false
	}
	copy(buf[:BlockSize], r.data[off:off+BlockSize])
	return true
}

func (r *RamDisk) WriteBlock4K(blockNum uint64, buf []byte) bool {
	off := blockNum * BlockSize
	if int(off)+BlockSize > len(r.data) || len(buf) < BlockSize {
		return false
	}
	copy(r.data[off:off+BlockSize], buf[:BlockSize])
	return true
}

func getU16(b []byte) uint16 {
	return uint16(b[0]) | uint16(b[1])<<8
}

func putU16(b []byte, v uint16) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
}

func getU32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func putU32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func getU64(b []byte) uint64 {
	return uint64(getU32(b[0:4])) | uint64(getU32(b[4:8]))<<32
}

func putU64(b []byte, v uint64) {
	putU32(b[0:4], uint32(v))
	putU32(b[4:8], uint32(v>>32))
}
