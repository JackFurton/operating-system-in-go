// Package vfs defines GoOS's Virtual Filesystem interfaces and mount router.
package vfs

import "errors"

var (
	ErrNotFound     = errors.New("no such file or directory")
	ErrExists       = errors.New("file or directory already exists")
	ErrNotDir       = errors.New("not a directory")
	ErrIsDir        = errors.New("is a directory")
	ErrReadOnly     = errors.New("filesystem is read-only")
	ErrNoSpace      = errors.New("no space left on device")
	ErrInvalidPath  = errors.New("invalid path")
	ErrNotEmpty     = errors.New("directory not empty")
	ErrIO           = errors.New("block I/O error")
)

// EntryType distinguishes regular files from directories.
type EntryType uint8

const (
	TypeFile EntryType = 1
	TypeDir  EntryType = 2
)

// Entry describes a file or directory in any mounted filesystem.
type Entry struct {
	Name string
	Type EntryType
	Size uint32
}

// BlockStore abstracts a 512-byte sector block device (VirtIO disk or RAM disk).
type BlockStore interface {
	ReadSector(lba uint64, buf []byte) bool
	WriteSector(lba uint64, buf []byte) bool
	Sectors() uint64
}

// Filesystem is implemented by each concrete filesystem (GoFS, procfs, etc.).
type Filesystem interface {
	Name() string
	List(path string) ([]Entry, error)
	Stat(path string) (Entry, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Mkdir(path string) error
	Remove(path string) error
}

var (
	rootFS Filesystem
	procFS Filesystem
)

// MountRoot registers the primary persistent filesystem at "/".
func MountRoot(fs Filesystem) {
	rootFS = fs
}

// MountProc registers the live kernel pseudo-filesystem at "/proc".
func MountProc(fs Filesystem) {
	procFS = fs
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

func resolve(path string) (Filesystem, string, bool) {
	clean := CleanPath(path)
	if procFS != nil && (clean == "/proc" || (len(clean) > 6 && clean[:6] == "/proc/")) {
		sub := "/"
		if len(clean) > 6 {
			sub = clean[5:]
		}
		return procFS, sub, true
	}
	if rootFS == nil {
		return nil, "", false
	}
	return rootFS, clean, false
}

// List returns directory entries at path (including virtual "proc" entry under "/").
func List(path string) ([]Entry, error) {
	clean := CleanPath(path)
	fs, sub, isProc := resolve(clean)
	if fs == nil {
		return nil, ErrNotFound
	}
	entries, err := fs.List(sub)
	if err != nil {
		return nil, err
	}
	if !isProc && clean == "/" && procFS != nil {
		hasProc := false
		for _, e := range entries {
			if e.Name == "proc" {
				hasProc = true
				break
			}
		}
		if !hasProc {
			entries = append(entries, Entry{Name: "proc", Type: TypeDir, Size: 0})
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
