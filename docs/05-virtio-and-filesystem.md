# Milestone 5: VirtIO MMIO Block Storage, VFS, GoFS & `/proc`

In Milestone 5, GoOS gains **persistent storage** on a real virtual hard disk (`disk.img`) via the industry-standard **VirtIO 1.2** protocol, plus a clean Go-interface **Virtual Filesystem (VFS)** mounting both our persistent on-disk **GoFS** and a live **`/proc`** pseudo-filesystem!

---

## 1. VirtIO 1.2 MMIO & Split Virtqueues (`pkg/virtio/mmio.go`, `blk.go`)

QEMU's `virt` machine provides 32 VirtIO MMIO slots starting at `0x0A00_0000` (each 512 bytes apart). Our driver discovers devices by scanning for `MagicValue == 0x74726976` (`"virt"`) and `DeviceID == 2` (Block Device).

### How DMA Virtqueues Work
Instead of copying bytes through slow I/O ports, VirtIO uses three ring buffers in RAM shared directly with the virtual disk controller:
1. **Descriptor Table (`VirtqDesc`)**: Describes DMA buffers (physical address, byte length, flags like `NEXT` and `WRITE`).
2. **Available Ring (`VirtqAvail`)**: The OS writes descriptor chain heads here and pokes `QueueNotify`.
3. **Used Ring (`VirtqUsed`)**: The hardware writes completed chain IDs here after DMA completes.

Every sector read/write submits a **3-descriptor chain**:
- Descriptor 0: 16-byte request header (`IN`/`OUT` + 64-bit sector LBA) — device reads
- Descriptor 1: 512-byte sector payload buffer — device writes (read) or reads (write)
- Descriptor 2: 1-byte status byte (`0 = OK`) — device writes

Memory barriers (`psci.DSB()`) ensure the CPU's writes to RAM are visible to the VirtIO device before ringing the doorbell (`QueueNotify`).

---

## 2. Go Interfaces for Storage & VFS (`pkg/vfs/vfs.go`)

This milestone showcases one of Go's greatest superpowers — **implicit interfaces**:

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

Because `gofs.FS` accepts any `vfs.BlockStore`, the exact same filesystem runs unmodified on either `virtio.BlockDevice` (real persistent disk) OR `gofs.RamDisk` (in-memory fallback)! And because `vfs` routes paths to any `vfs.Filesystem`, reading `/README.txt` talks to the VirtIO disk while reading `/proc/tasks` dynamically renders live kernel scheduler state!

---

## 3. GoFS On-Disk Layout (`pkg/fs/gofs/gofs.go`)

GoFS uses 4 KiB blocks (8 sectors per block):
- **Block 0**: Superblock (`"GOOSFS01"`, version, total blocks)
- **Blocks 1–4**: 64 inodes (256 bytes each: type, parent inode, size, name, 16 direct block pointers -> up to 64 KiB per file)
- **Block 5**: Free-block allocation bitmap
- **Blocks 6+**: File data blocks

Our automated test harness (`make test`) boots GoOS **twice** on the same `test_disk.img`:
- **Boot #1**: Formats the blank disk, creates `/data/persist.txt`, powers off via PSCI.
- **Boot #2**: Detects `"GOOSFS01"`, mounts without reformatting, and verifies `/data/persist.txt` survived the reboot byte-for-byte!
