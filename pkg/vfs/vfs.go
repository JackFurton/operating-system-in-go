// Package vfs defines GoOS's Virtual Filesystem interfaces, streaming File handles,
// prefix mount table, and pipes.
package vfs

import (
	"errors"
	"io"

	"github.com/JackFurton/operating-system-in-go/pkg/ksync"
)

var (
	ErrNotFound    = errors.New("no such file or directory")
	ErrExists      = errors.New("file or directory already exists")
	ErrNotDir      = errors.New("not a directory")
	ErrIsDir       = errors.New("is a directory")
	ErrReadOnly    = errors.New("filesystem is read-only")
	ErrNoSpace     = errors.New("no space left on device")
	ErrInvalidPath = errors.New("invalid path")
	ErrNotEmpty    = errors.New("directory not empty")
	ErrIO          = errors.New("block I/O error")
	ErrInvalid     = errors.New("invalid argument")
	ErrClosed      = errors.New("file already closed")
	ErrBrokenPipe  = errors.New("broken pipe")
	ErrUnsupported = errors.New("operation not supported")

	EOF = io.EOF
)

// Open flags (POSIX-compatible bitmask).
const (
	O_RDONLY = 0x000
	O_WRONLY = 0x001
	O_RDWR   = 0x002
	O_ACCMOD = 0x003
	O_CREATE = 0x040
	O_TRUNC  = 0x200
	O_APPEND = 0x400
)

// Seek whence values.
const (
	SeekStart   = 0
	SeekCurrent = 1
	SeekEnd     = 2
)

// EntryType distinguishes regular files, directories, devices, and pipes.
type EntryType uint8

const (
	TypeFile EntryType = 1
	TypeDir  EntryType = 2
	TypeChar EntryType = 3
	TypePipe EntryType = 4
)

// Entry describes a file or directory in any mounted filesystem.
type Entry struct {
	Name    string
	Type    EntryType
	Size    uint32
	ModTime uint64
}

// FileInfo is metadata returned by File.Stat().
type FileInfo = Entry

// BlockStore abstracts a 512-byte sector block device (VirtIO disk or RAM disk).
type BlockStore interface {
	ReadSector(lba uint64, buf []byte) bool
	WriteSector(lba uint64, buf []byte) bool
	Sectors() uint64
}

// BlockStore4K is an optional BlockStore extension supporting single-request 4 KiB transfers.
type BlockStore4K interface {
	ReadBlock4K(blockNum uint64, buf []byte) bool
	WriteBlock4K(blockNum uint64, buf []byte) bool
}

// Flusher is an optional BlockStore extension supporting explicit disk cache flushes.
type Flusher interface {
	Flush() bool
}

// File is an open streaming handle for regular files, devices, and pipes.
type File interface {
	Read(p []byte) (int, error)
	Write(p []byte) (int, error)
	Seek(offset int64, whence int) (int64, error)
	Close() error
	Stat() (FileInfo, error)
}

// Filesystem is implemented by each concrete filesystem (GoFS, procfs, devfs, etc.).
type Filesystem interface {
	Name() string
	List(path string) ([]Entry, error)
	Stat(path string) (Entry, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Mkdir(path string) error
	Remove(path string) error
}

// Opener is an optional Filesystem extension for native streaming file handles.
type Opener interface {
	Open(path string, flags int) (File, error)
}

// Renamer is an optional Filesystem extension for atomic rename/move.
type Renamer interface {
	Rename(oldPath, newPath string) error
}

// Syncer is an optional Filesystem extension for flushing cached writes to storage.
type Syncer interface {
	Sync() error
}

// MountInfo describes a registered mount point.
type MountInfo struct {
	Prefix string
	FSName string
}

const maxMounts = 16

type mountEntry struct {
	prefix string
	fs     Filesystem
}

var (
	mountLock  ksync.SpinLock
	mounts     [maxMounts]mountEntry
	mountCount int
)

func init() {
	_ = Mount("/dev", newDevFS())
}

// Mount registers fs at the given prefix path (e.g., "/", "/proc", "/dev").
// If a filesystem is already mounted at prefix, it is replaced.
func Mount(prefix string, fs Filesystem) error {
	if fs == nil {
		return ErrInvalid
	}
	clean := CleanPath(prefix)

	mountLock.Lock()
	defer mountLock.Unlock()

	for i := 0; i < mountCount; i++ {
		if mounts[i].prefix == clean {
			mounts[i].fs = fs
			return nil
		}
	}
	if mountCount >= maxMounts {
		return ErrNoSpace
	}
	mounts[mountCount] = mountEntry{prefix: clean, fs: fs}
	mountCount++
	return nil
}

// MountRoot registers the primary persistent filesystem at "/".
func MountRoot(fs Filesystem) {
	_ = Mount("/", fs)
}

// MountProc registers the live kernel pseudo-filesystem at "/proc".
func MountProc(fs Filesystem) {
	_ = Mount("/proc", fs)
}

// Mounts returns a snapshot of currently mounted filesystems.
func Mounts() []MountInfo {
	mountLock.Lock()
	n := mountCount
	var tmp [maxMounts]MountInfo
	for i := 0; i < n; i++ {
		tmp[i] = MountInfo{
			Prefix: mounts[i].prefix,
			FSName: mounts[i].fs.Name(),
		}
	}
	mountLock.Unlock()

	out := make([]MountInfo, n)
	for i := 0; i < n; i++ {
		out[i] = tmp[i]
	}
	return out
}

// CleanPath normalizes a POSIX-like path to start with "/" with no trailing slash (except "/").
func CleanPath(p string) string {
	if len(p) == 0 {
		return "/"
	}
	var parts []string
	i := 0
	for i < len(p) {
		for i < len(p) && p[i] == '/' {
			i++
		}
		start := i
		for i < len(p) && p[i] != '/' {
			i++
		}
		seg := p[start:i]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
			continue
		}
		parts = append(parts, seg)
	}
	if len(parts) == 0 {
		return "/"
	}
	out := ""
	for _, seg := range parts {
		out += "/" + seg
	}
	return out
}

func splitParentBase(clean string) (string, string) {
	if clean == "/" {
		return "/", ""
	}
	last := 0
	for i := 0; i < len(clean); i++ {
		if clean[i] == '/' {
			last = i
		}
	}
	if last == 0 {
		return "/", clean[1:]
	}
	return clean[:last], clean[last+1:]
}

// resolve performs longest-prefix mount matching for path.
func resolve(path string) (Filesystem, string, string) {
	clean := CleanPath(path)

	mountLock.Lock()
	var bestFS Filesystem
	bestPrefix := ""
	bestLen := -1

	for i := 0; i < mountCount; i++ {
		p := mounts[i].prefix
		if p == "/" {
			if 1 > bestLen {
				bestFS = mounts[i].fs
				bestPrefix = p
				bestLen = 1
			}
			continue
		}
		if clean == p || (len(clean) > len(p) && clean[:len(p)] == p && clean[len(p)] == '/') {
			if len(p) > bestLen {
				bestFS = mounts[i].fs
				bestPrefix = p
				bestLen = len(p)
			}
		}
	}
	mountLock.Unlock()

	if bestFS == nil {
		return nil, "", ""
	}
	if bestPrefix == "/" {
		return bestFS, clean, bestPrefix
	}
	if clean == bestPrefix {
		return bestFS, "/", bestPrefix
	}
	return bestFS, clean[len(bestPrefix):], bestPrefix
}

// List returns directory entries at path (including virtual mount points under their parent dir).
func List(path string) ([]Entry, error) {
	clean := CleanPath(path)
	fs, sub, _ := resolve(clean)
	if fs == nil {
		return nil, ErrNotFound
	}
	entries, err := fs.List(sub)
	if err != nil {
		return nil, err
	}

	// Synthesize child mount point entries (e.g., "proc", "dev" under "/").
	mountLock.Lock()
	var extra [maxMounts]string
	extraN := 0
	for i := 0; i < mountCount; i++ {
		p := mounts[i].prefix
		if p == "/" {
			continue
		}
		parent, base := splitParentBase(p)
		if parent == clean && base != "" {
			extra[extraN] = base
			extraN++
		}
	}
	mountLock.Unlock()

	for i := 0; i < extraN; i++ {
		name := extra[i]
		exists := false
		for _, e := range entries {
			if e.Name == name {
				exists = true
				break
			}
		}
		if !exists {
			entries = append(entries, Entry{Name: name, Type: TypeDir, Size: 0})
		}
	}
	return entries, nil
}

// Stat returns metadata for path.
func Stat(path string) (Entry, error) {
	fs, sub, _ := resolve(path)
	if fs == nil {
		return Entry{}, ErrNotFound
	}
	return fs.Stat(sub)
}

// ReadFile reads an entire file from the mounted filesystem.
func ReadFile(path string) ([]byte, error) {
	fs, sub, _ := resolve(path)
	if fs == nil {
		return nil, ErrNotFound
	}
	return fs.ReadFile(sub)
}

// WriteFile creates or overwrites a file on the mounted filesystem.
func WriteFile(path string, data []byte) error {
	fs, sub, _ := resolve(path)
	if fs == nil {
		return ErrNotFound
	}
	return fs.WriteFile(sub, data)
}

// Mkdir creates a directory at path.
func Mkdir(path string) error {
	fs, sub, _ := resolve(path)
	if fs == nil {
		return ErrNotFound
	}
	return fs.Mkdir(sub)
}

// Remove deletes a file or empty directory at path.
func Remove(path string) error {
	fs, sub, _ := resolve(path)
	if fs == nil {
		return ErrNotFound
	}
	return fs.Remove(sub)
}

// Rename atomically renames/moves oldPath to newPath within the same filesystem.
func Rename(oldPath, newPath string) error {
	fs1, sub1, pfx1 := resolve(oldPath)
	fs2, sub2, pfx2 := resolve(newPath)
	if fs1 == nil || fs2 == nil {
		return ErrNotFound
	}
	if pfx1 == pfx2 {
		if r, ok := fs1.(Renamer); ok {
			return r.Rename(sub1, sub2)
		}
	}
	// Fallback for filesystems without Renamer (regular files only).
	st, err := fs1.Stat(sub1)
	if err != nil {
		return err
	}
	if st.Type == TypeDir {
		return ErrUnsupported
	}
	data, err := fs1.ReadFile(sub1)
	if err != nil {
		return err
	}
	if err := fs2.WriteFile(sub2, data); err != nil {
		return err
	}
	return fs1.Remove(sub1)
}

// Open opens a streaming File handle at path with the specified O_* flags.
func Open(path string, flags int) (File, error) {
	fs, sub, _ := resolve(path)
	if fs == nil {
		return nil, ErrNotFound
	}
	if opener, ok := fs.(Opener); ok {
		return opener.Open(sub, flags)
	}
	return openFallback(fs, sub, flags)
}

// Sync flushes all mounted filesystems that support durable writeback.
func Sync() error {
	mountLock.Lock()
	n := mountCount
	var fss [maxMounts]Filesystem
	for i := 0; i < n; i++ {
		fss[i] = mounts[i].fs
	}
	mountLock.Unlock()

	var firstErr error
	for i := 0; i < n; i++ {
		if s, ok := fss[i].(Syncer); ok {
			if err := s.Sync(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// memFile wraps filesystems that don't natively implement Opener (e.g., procfs).
type memFile struct {
	fs     Filesystem
	path   string
	flags  int
	buf    []byte
	pos    int64
	dirty  bool
	closed bool
}

func openFallback(fs Filesystem, sub string, flags int) (File, error) {
	acc := flags & O_ACCMOD
	writable := acc == O_WRONLY || acc == O_RDWR

	st, err := fs.Stat(sub)
	if err != nil {
		if !writable || flags&O_CREATE == 0 {
			return nil, err
		}
		if err := fs.WriteFile(sub, nil); err != nil {
			return nil, err
		}
		return &memFile{fs: fs, path: sub, flags: flags, dirty: true}, nil
	}
	if st.Type == TypeDir {
		return nil, ErrIsDir
	}

	var data []byte
	if writable && flags&O_TRUNC != 0 {
		data = nil
	} else {
		data, err = fs.ReadFile(sub)
		if err != nil {
			return nil, err
		}
	}
	f := &memFile{
		fs:    fs,
		path:  sub,
		flags: flags,
		buf:   data,
		dirty: writable && flags&O_TRUNC != 0,
	}
	if flags&O_APPEND != 0 {
		f.pos = int64(len(f.buf))
	}
	return f, nil
}

func (f *memFile) Read(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	if (f.flags & O_ACCMOD) == O_WRONLY {
		return 0, ErrInvalid
	}
	if f.pos >= int64(len(f.buf)) {
		return 0, io.EOF
	}
	n := copy(p, f.buf[f.pos:])
	f.pos += int64(n)
	return n, nil
}

func (f *memFile) Write(p []byte) (int, error) {
	if f.closed {
		return 0, ErrClosed
	}
	acc := f.flags & O_ACCMOD
	if acc != O_WRONLY && acc != O_RDWR {
		return 0, ErrReadOnly
	}
	if f.flags&O_APPEND != 0 {
		f.pos = int64(len(f.buf))
	}
	end := int(f.pos) + len(p)
	if end > len(f.buf) {
		nb := make([]byte, end)
		copy(nb, f.buf)
		f.buf = nb
	}
	copy(f.buf[f.pos:], p)
	f.pos += int64(len(p))
	f.dirty = true
	return len(p), nil
}

func (f *memFile) Seek(offset int64, whence int) (int64, error) {
	if f.closed {
		return 0, ErrClosed
	}
	var base int64
	switch whence {
	case SeekStart:
		base = 0
	case SeekCurrent:
		base = f.pos
	case SeekEnd:
		base = int64(len(f.buf))
	default:
		return 0, ErrInvalid
	}
	next := base + offset
	if next < 0 {
		return 0, ErrInvalid
	}
	f.pos = next
	return next, nil
}

func (f *memFile) Stat() (FileInfo, error) {
	if f.closed {
		return FileInfo{}, ErrClosed
	}
	st, err := f.fs.Stat(f.path)
	if err != nil {
		return FileInfo{}, err
	}
	st.Size = uint32(len(f.buf))
	return st, nil
}

func (f *memFile) Close() error {
	if f.closed {
		return nil
	}
	f.closed = true
	if f.dirty {
		return f.fs.WriteFile(f.path, f.buf)
	}
	return nil
}
