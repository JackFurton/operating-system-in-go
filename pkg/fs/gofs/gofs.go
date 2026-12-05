// Package gofs implements GoOS's persistent on-disk filesystem ("GoFS").
//
// On-disk layout (Block size = 4096 bytes = 8 x 512-byte sectors):
//   Block 0      : Superblock (magic "GOOSFS01", version, totalBlocks)
//   Blocks 1..4  : Inode table (64 inodes x 256 bytes each = 16 KiB)
//   Block 5      : Data block allocation bitmap (tracks blocks 6..totalBlocks-1)
//   Blocks 6..N  : File data blocks (each inode holds up to 16 direct blocks = 64 KiB)
package gofs

import (
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

const (
	BlockSize       = 4096
	SectorsPerBlock = BlockSize / 512

	SuperBlockNum  = 0
	InodeStartBlk  = 1
	InodeBlocks    = 4
	BitmapBlockNum = 5
	DataStartBlk   = 6

	MaxInodes        = 64
	InodeSize        = 256
	MaxNameLen       = 63
	MaxDirectBlocks  = 16
	MaxFileSize      = MaxDirectBlocks * BlockSize // 64 KiB

	magicStr = "GOOSFS01"
	version  = uint32(1)
)

const (
	inodeFree uint8 = 0
	inodeFile uint8 = 1
	inodeDir  uint8 = 2
)

type inode struct {
	typ    uint8
	parent uint16
	size   uint32
	name   string
	blocks [MaxDirectBlocks]uint32
}

// FS is an active mounted GoFS instance backed by a vfs.BlockStore.
type FS struct {
	dev         vfs.BlockStore
	totalBlocks uint32
	inodes      [MaxInodes]inode
	bitmap      [BlockSize]byte
	formatted   bool
}

// Mount reads the superblock from dev. If no valid GoFS signature is found,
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

	var sb [BlockSize]byte
	if !fs.readBlock(SuperBlockNum, sb[:]) {
		return nil, false, vfs.ErrIO
	}

	if string(sb[0:8]) == magicStr && getU32(sb[8:12]) == version {
		if err := fs.loadMetadata(); err != nil {
			return nil, false, err
		}
		return fs, false, nil
	}

	// Blank disk: format fresh GoFS!
	if err := fs.format(); err != nil {
		return nil, false, err
	}
	fs.formatted = true
	return fs, true, nil
}

// Name returns the filesystem name.
func (fs *FS) Name() string { return "gofs" }

func (fs *FS) format() error {
	for i := range fs.inodes {
		fs.inodes[i] = inode{}
	}
	for i := range fs.bitmap {
		fs.bitmap[i] = 0
	}

	// Mark metadata blocks 0..DataStartBlk-1 as used in bitmap.
	for b := uint32(0); b < DataStartBlk; b++ {
		fs.setBlockUsed(b, true)
	}

	// Inode 0 is root directory "/".
	fs.inodes[0] = inode{
		typ:    inodeDir,
		parent: 0,
		name:   "/",
	}

	if err := fs.flushSuperblock(); err != nil {
		return err
	}
	if err := fs.flushMetadata(); err != nil {
		return err
	}

	// Seed welcome files on a freshly formatted disk.
	_ = fs.WriteFile("/README.txt", []byte(
		"Welcome to GoOS!\n"+
			"This file lives on a real VirtIO block disk formatted with GoFS.\n"+
			"Try creating or editing files with `write` and `cat`, then reboot!\n",
	))
	_ = fs.Mkdir("/etc")
	_ = fs.WriteFile("/etc/motd", []byte(
		"GoOS AArch64 — Bare-Metal Operating System in Go\n"+
			"Type `help` for commands or `gui` for the graphical desktop!\n",
	))
	return nil
}

func (fs *FS) flushSuperblock() error {
	var sb [BlockSize]byte
	copy(sb[0:8], magicStr)
	putU32(sb[8:12], version)
	putU32(sb[12:16], fs.totalBlocks)
	putU32(sb[16:20], MaxInodes)
	if !fs.writeBlock(SuperBlockNum, sb[:]) {
		return vfs.ErrIO
	}
	return nil
}

func (fs *FS) loadMetadata() error {
	var blk [BlockSize]byte
	inodesPerBlk := BlockSize / InodeSize
	for b := 0; b < InodeBlocks; b++ {
		if !fs.readBlock(uint32(InodeStartBlk+b), blk[:]) {
			return vfs.ErrIO
		}
		for slot := 0; slot < inodesPerBlk; slot++ {
			idx := b*inodesPerBlk + slot
			if idx >= MaxInodes {
				break
			}
			off := slot * InodeSize
			raw := blk[off : off+InodeSize]
			in := inode{
				typ:    raw[0],
				parent: getU16(raw[2:4]),
				size:   getU32(raw[4:8]),
			}
			nameLen := int(raw[1])
			if nameLen > MaxNameLen {
				nameLen = MaxNameLen
			}
			in.name = string(raw[8 : 8+nameLen])
			for j := 0; j < MaxDirectBlocks; j++ {
				in.blocks[j] = getU32(raw[128+j*4 : 132+j*4])
			}
			fs.inodes[idx] = in
		}
	}
	if !fs.readBlock(BitmapBlockNum, fs.bitmap[:]) {
		return vfs.ErrIO
	}
	return nil
}

func (fs *FS) flushMetadata() error {
	var blk [BlockSize]byte
	inodesPerBlk := BlockSize / InodeSize
	for b := 0; b < InodeBlocks; b++ {
		for i := range blk {
			blk[i] = 0
		}
		for slot := 0; slot < inodesPerBlk; slot++ {
			idx := b*inodesPerBlk + slot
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
			for j := 0; j < MaxDirectBlocks; j++ {
				putU32(raw[128+j*4:132+j*4], in.blocks[j])
			}
		}
		if !fs.writeBlock(uint32(InodeStartBlk+b), blk[:]) {
			return vfs.ErrIO
		}
	}
	if !fs.writeBlock(BitmapBlockNum, fs.bitmap[:]) {
		return vfs.ErrIO
	}
	return nil
}

func (fs *FS) isBlockUsed(blk uint32) bool {
	if blk/8 >= BlockSize {
		return true
	}
	return (fs.bitmap[blk/8] & (1 << (blk % 8))) != 0
}

func (fs *FS) setBlockUsed(blk uint32, used bool) {
	if blk/8 >= BlockSize {
		return
	}
	if used {
		fs.bitmap[blk/8] |= 1 << (blk % 8)
	} else {
		fs.bitmap[blk/8] &^= 1 << (blk % 8)
	}
}

func (fs *FS) allocDataBlock() (uint32, bool) {
	maxBlk := fs.totalBlocks
	if maxBlk > BlockSize*8 {
		maxBlk = BlockSize * 8
	}
	for b := uint32(DataStartBlk); b < maxBlk; b++ {
		if !fs.isBlockUsed(b) {
			fs.setBlockUsed(b, true)
			return b, true
		}
	}
	return 0, false
}

func (fs *FS) freeInodeBlocks(in *inode) {
	for i := 0; i < MaxDirectBlocks; i++ {
		if in.blocks[i] != 0 {
			fs.setBlockUsed(in.blocks[i], false)
			in.blocks[i] = 0
		}
	}
}

func (fs *FS) readBlock(blk uint32, dst []byte) bool {
	baseLBA := uint64(blk) * SectorsPerBlock
	for s := 0; s < SectorsPerBlock; s++ {
		if !fs.dev.ReadSector(baseLBA+uint64(s), dst[s*512:(s+1)*512]) {
			return false
		}
	}
	return true
}

func (fs *FS) writeBlock(blk uint32, src []byte) bool {
	baseLBA := uint64(blk) * SectorsPerBlock
	for s := 0; s < SectorsPerBlock; s++ {
		if !fs.dev.WriteSector(baseLBA+uint64(s), src[s*512:(s+1)*512]) {
			return false
		}
	}
	return true
}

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

func (fs *FS) lookup(path string) (int, error) {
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

func (fs *FS) allocInode() (int, bool) {
	for i := 1; i < MaxInodes; i++ {
		if fs.inodes[i].typ == inodeFree {
			return i, true
		}
	}
	return -1, false
}

// List returns all entries in directory path.
func (fs *FS) List(path string) ([]vfs.Entry, error) {
	idx, err := fs.lookup(path)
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
				Name: in.name,
				Type: et,
				Size: in.size,
			})
		}
	}
	return out, nil
}

// Stat returns metadata for path.
func (fs *FS) Stat(path string) (vfs.Entry, error) {
	idx, err := fs.lookup(path)
	if err != nil {
		return vfs.Entry{}, err
	}
	in := &fs.inodes[idx]
	et := vfs.TypeFile
	if in.typ == inodeDir {
		et = vfs.TypeDir
	}
	return vfs.Entry{Name: in.name, Type: et, Size: in.size}, nil
}

// ReadFile loads an entire regular file from disk.
func (fs *FS) ReadFile(path string) ([]byte, error) {
	idx, err := fs.lookup(path)
	if err != nil {
		return nil, err
	}
	in := &fs.inodes[idx]
	if in.typ == inodeDir {
		return nil, vfs.ErrIsDir
	}
	out := make([]byte, in.size)
	var blk [BlockSize]byte
	rem := int(in.size)
	off := 0
	for b := 0; b < MaxDirectBlocks && rem > 0; b++ {
		if in.blocks[b] == 0 {
			break
		}
		if !fs.readBlock(in.blocks[b], blk[:]) {
			return nil, vfs.ErrIO
		}
		n := BlockSize
		if rem < n {
			n = rem
		}
		copy(out[off:off+n], blk[:n])
		off += n
		rem -= n
	}
	return out, nil
}

// WriteFile creates or overwrites a regular file and persists it to disk.
func (fs *FS) WriteFile(path string, data []byte) error {
	if len(data) > MaxFileSize {
		return vfs.ErrNoSpace
	}
	parentPath, base := splitParentBase(path)
	if base == "" || len(base) > MaxNameLen {
		return vfs.ErrInvalidPath
	}
	parentIdx, err := fs.lookup(parentPath)
	if err != nil {
		return err
	}
	if fs.inodes[parentIdx].typ != inodeDir {
		return vfs.ErrNotDir
	}

	idx, err := fs.lookup(path)
	if err == nil {
		if fs.inodes[idx].typ == inodeDir {
			return vfs.ErrIsDir
		}
		fs.freeInodeBlocks(&fs.inodes[idx])
	} else {
		var ok bool
		idx, ok = fs.allocInode()
		if !ok {
			return vfs.ErrNoSpace
		}
		fs.inodes[idx] = inode{
			typ:    inodeFile,
			parent: uint16(parentIdx),
			name:   base,
		}
	}

	in := &fs.inodes[idx]
	in.size = uint32(len(data))

	var blk [BlockSize]byte
	numBlks := (len(data) + BlockSize - 1) / BlockSize
	for b := 0; b < numBlks; b++ {
		blkNum, ok := fs.allocDataBlock()
		if !ok {
			fs.freeInodeBlocks(in)
			in.size = 0
			return vfs.ErrNoSpace
		}
		in.blocks[b] = blkNum
		for i := range blk {
			blk[i] = 0
		}
		start := b * BlockSize
		end := start + BlockSize
		if end > len(data) {
			end = len(data)
		}
		copy(blk[:], data[start:end])
		if !fs.writeBlock(blkNum, blk[:]) {
			return vfs.ErrIO
		}
	}

	return fs.flushMetadata()
}

// Mkdir creates a new directory at path.
func (fs *FS) Mkdir(path string) error {
	parentPath, base := splitParentBase(path)
	if base == "" || len(base) > MaxNameLen {
		return vfs.ErrInvalidPath
	}
	parentIdx, err := fs.lookup(parentPath)
	if err != nil {
		return err
	}
	if fs.inodes[parentIdx].typ != inodeDir {
		return vfs.ErrNotDir
	}
	if _, err := fs.lookup(path); err == nil {
		return vfs.ErrExists
	}
	idx, ok := fs.allocInode()
	if !ok {
		return vfs.ErrNoSpace
	}
	fs.inodes[idx] = inode{
		typ:    inodeDir,
		parent: uint16(parentIdx),
		name:   base,
	}
	return fs.flushMetadata()
}

// Remove deletes a file or empty directory and persists metadata to disk.
func (fs *FS) Remove(path string) error {
	idx, err := fs.lookup(path)
	if err != nil {
		return err
	}
	if idx == 0 {
		return vfs.ErrInvalidPath
	}
	if fs.inodes[idx].typ == inodeDir {
		for i := 1; i < MaxInodes; i++ {
			if fs.inodes[i].typ != inodeFree && int(fs.inodes[i].parent) == idx {
				return vfs.ErrNotEmpty
			}
		}
	}
	fs.freeInodeBlocks(&fs.inodes[idx])
	fs.inodes[idx] = inode{}
	return fs.flushMetadata()
}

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
