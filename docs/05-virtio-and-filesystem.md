# Milestone 5: VirtIO MMIO Block Storage, VFS, GoFS, and `/proc`

Milestone 5 adds persistent disk storage via VirtIO 1.2 MMIO, a VFS mount layer, a persistent on-disk filesystem (`GoFS`), and a read-only `/proc` pseudo-filesystem.

## VirtIO 1.2 MMIO and split virtqueues (`pkg/virtio/mmio.go`, `blk.go`)

QEMU `virt` exposes 32 VirtIO MMIO slots starting at `0x0A00_0000` (512 bytes apart). `virtio.FindDevice` scans for `MagicValue == 0x74726976` (`"virt"`), `Version >= 2`, and `DeviceID == 2` (block device).

Data moves over DMA through three PMM-backed ring structures:
1. Descriptor table (`VirtqDesc`): physical buffer address, byte length, and flags (`NEXT`, `WRITE`).
2. Available ring (`VirtqAvail`): driver posts chain heads here and writes `QueueNotify`.
3. Used ring (`VirtqUsed`): device posts completed chain IDs here after DMA finishes.

Each 512-byte sector read or write submits a 3-descriptor chain:
- Descriptor 0: 16-byte request header (`IN`/`OUT` plus 64-bit sector LBA), device-readable.
- Descriptor 1: 512-byte sector buffer, device-writable on read or device-readable on write.
- Descriptor 2: 1-byte status result (`0 = OK`), device-writable.

`psci.DSB()` barriers ensure descriptor and buffer writes are visible in RAM before ringing `QueueNotify`.

## Storage and VFS interfaces (`pkg/vfs/vfs.go`)

Two small Go interfaces decouple storage, filesystems, and callers:

```go
type BlockStore interface {
    ReadSector(lba uint64, buf []byte) bool
    WriteSector(lba uint64, buf []byte) bool
    Sectors() uint64
}

type Filesystem interface {
    Name() string
    List(path string) ([]Entry, error)
    Stat(path string) (Entry, error)
    ReadFile(path string) ([]byte, error)
    WriteFile(path string, data []byte) error
    Mkdir(path string) error
    Remove(path string) error
}
```

`gofs.FS` runs on any `vfs.BlockStore`, so it works unchanged on either `virtio.BlockDevice` or the `gofs.RamDisk` fallback when QEMU boots without a disk image. `vfs` routes `/proc/*` to `procfs` and everything else to `gofs`.

## GoFS on-disk layout (`pkg/fs/gofs/gofs.go`)

GoFS uses 4 KiB blocks (8 sectors per block):
- Block 0: superblock (`"GOOSFS01"`, version 1, total blocks, inode count)
- Blocks 1..4: 64 inodes, 256 bytes each (type, parent inode, size, name, 16 direct block pointers, max 64 KiB per file)
- Block 5: data block allocation bitmap
- Blocks 6+: file data blocks

`make test` boots QEMU twice against the same `test_disk.img`: boot 1 formats the blank disk and writes a file, and boot 2 mounts the existing superblock without reformatting and reads the file back.
