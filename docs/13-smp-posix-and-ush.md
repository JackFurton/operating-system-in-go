# Milestones 13–15: GoFS v2, True 4-Core SMP, POSIX EL0 & `/bin/ush`

Milestones 13 through 15 transform GoOS from a single-core kernel with toy EL0 demos into a true 4-core SMP operating system with a 4 KiB-block cached filesystem, streaming pipes, an expandable SMP Go runtime heap, interrupt-driven VirtIO drivers, 29 POSIX/networking syscalls, per-process `TTBR0_EL1` address spaces, and a self-hosting interactive EL0 shell (`/bin/ush`).

---

## M13: GoFS v2, Streaming VFS, `/dev`, and Composable Shell

### GoFS v2 on-disk layout & PMM LRU block cache (`pkg/fs/gofs/gofs.go`)

GoFS v2 (`magic = "GOOSFS02"`, `version = 2`) upgrades storage to 4 KiB blocks (8 × 512-byte sectors) and keeps all cache and scratch memory in PMM pages to avoid TinyGo leaking-heap churn:
- **Block 0**: Superblock (`GOOSFS02`, geometry, inode count).
- **Blocks 1..16**: Inode table — **256 inodes** × 256 bytes each (64 KiB total), storing type, parent, size, name (up to 63 bytes), `mtime`/`ctime`, 16 direct block pointers, and 1 single-indirect block pointer.
- **Block 17**: Allocation bitmap (tracks up to 32,768 blocks = 128 MiB).
- **Blocks 18..N**: Data and single-indirect blocks. Each file can address `16 + 1024 = 1,040` blocks = **4,259,840 bytes (>4 MiB)**.
- **LRU block cache**: 64 fixed 4 KiB PMM-backed slots (256 KiB) with dirty inode-block and bitmap tracking for minimal writeback.
- **4 KiB VirtIO transfers + barriers**: When backed by `virtio.BlockDevice` (`vfs.BlockStore4K` + `vfs.Flusher`), GoFS issues single-request 4 KiB `ReadBlock4K`/`WriteBlock4K` transfers and `VIRTIO_BLK_T_FLUSH` barriers on `vfs.Sync()`.

### Streaming FD/pipe VFS & `/dev` (`pkg/vfs/vfs.go`, `pipe.go`, `devfs.go`)

- `vfs.Open(path, flags)` returns a streaming `vfs.File` (`Read`, `Write`, `Seek`, `Stat`, `Close`) supporting `O_RDONLY`, `O_WRONLY`, `O_RDWR`, `O_CREAT`, `O_TRUNC`, and `O_APPEND`.
- `vfs.Pipe()` creates a bounded 4 KiB in-memory ring-buffer pipe backed by a single PMM page that is freed automatically when both reader and writer close.
- `/dev` (`devfs`) provides character devices `/dev/null`, `/dev/zero`, and `/dev/tty`, alongside `/proc` (`procfs`: `version`, `uptime`, `meminfo`, `tasks`, `cpuinfo`).

### Composable kernel shell (`pkg/shell/parser.go`, `io.go`, `shell.go`, `cmds.go`)

The kernel shell now parses and executes full Unix-style command lines:
- Multi-stage pipelines (`|`), file redirection (`<`, `>`, `>>`), command chains (`;`, `&&`), single/double quotes, backslash escapes, and `$VAR`/`${VAR}`/`$?` expansion (`env`, `export`, `unset`).
- `$PATH` lookup (default `/bin`) so EL0 binaries and `.gs` scripts run directly by name (e.g., `ucat /README.txt | uwc -l`).
- `Tab` completion for commands and VFS paths, 32-entry command history, and `Ctrl-C` job interruption.

---

## M14: True 4-Core SMP Scheduling, Expandable Go Heap & VirtIO Waitqueues

### Per-core GICv2 `GICC`, SGI IPIs & 4-core scheduler (`pkg/gic/gicv2.go`, `pkg/sched/sched.go`, `pkg/smp/smp.go`)

In v1.0.0, secondary cores waited in a spin-loop for prime-bench jobs. In v2.0.0, every online Cortex-A53 core (0..3) joins the preemptive scheduler:
1. After enabling the shared MMU in `secondaryEntry`, each secondary core calls `gic.InitCPU()` to configure its banked `GICC` CPU Interface and enable reschedule **SGI 0** (`gic.SGIResched`), followed by `timer.InitSecondary()` for its local 100 Hz ARM Generic Timer (PPI 30).
2. The core enters `sched.SecondaryLoop(coreID)`, unmasking IRQs and scheduling ready tasks from the shared 64-slot task table under `schedLock`.
3. Each task carries an `onCPU` ownership field (`-1` when not running, `0..3` while executing) and optional `pinCPU` affinity (the serial shell stays pinned to Core 0 alongside PL011 UART0 SPI 33; all daemons, pipelines, EL0 user processes, and SMP workers run across all 4 cores).
4. `sched.SpawnArg` and `sched.WakeAll` send GICv2 SGI 0 (`gic.SendSGI` / `gic.SendSGIOthers`) to kick idle cores out of `WFI` immediately. `cores bench` spawns real parallel worker tasks across all 4 cores and aggregates `9592` primes in `[2, 100000)`.

### Expandable PMM-backed SMP Go runtime heap (`kernel/runtime_bridge.go`, `pkg/mm/goheap.go`)

TinyGo's bare-metal leaking allocator (`runtime.alloc`) is unsynchronized and bounded to the static `_go_heap` section. At boot, `initSMPAllocator()` decodes the branch inside `goosAllocProbe` to find `runtime.alloc`, patches its entry with an unconditional AArch64 `B goosSMPAlloc` instruction, and flushes the I-cache (`mm.SyncICacheRange`):
- **Fast path**: masks IRQs, acquires `goAllocLock` (`ldaxr`/`stlxr`), bumps `runtime.heapptr` inside the active chunk, unlocks, restores IRQs, and zeros the returned slice in parallel outside the lock.
- **Expansion path**: when the active chunk fills, `goosSMPAlloc` drops the lock and requests a contiguous **2 MiB (512-page)** chunk from the PMM via `mm.AllocContiguousPagesReserve`, always preserving at least **16 MiB (4,096 pages)** of PMM headroom for EL0 processes, stacks, and caches. A generation counter prevents duplicate chunk leaks if two cores hit a boundary simultaneously.
- Live counters (`go_heap_used`, `go_heap_cap`, `go_heap_chunks`) are exposed via `mm.GoHeapStats()`, `meminfo`, `/proc/meminfo`, and `/api/diagnostics`.

### Interrupt-driven VirtIO waitqueues (`pkg/virtio/mmio.go`, `blk.go`, `net.go`)

`Transport.EnableIRQ` binds each VirtIO MMIO slot's GIC SPI (`48 + Slot`), acknowledges the level-triggered `RegInterruptStatus` before `GICC_EOIR`, increments `irqSeq`, and calls `sched.WakeAll(t.IRQWaitKey())`. Both `virtio-blk` DMA requests and the `netd` RX loop sleep cleanly on scheduler waitqueues (`WaitIRQ` / `WaitRX`) instead of spinning, keeping idle CPU usage near zero while waking immediately on disk completions, incoming packets, or loopback frames.

---

## M15: Per-Process `TTBR0_EL1` POSIX EL0 Userspace & `/bin/ush`

### Isolated `TTBR0_EL1` address spaces (`pkg/mm/mmu.go`, `pkg/user/elf.go`, `uaccess.go`)

Each EL0 process (up to `MaxProcs = 16`) gets its own 3-level AArch64 page table (`mm.NewUserPageTable()`) cloned with kernel EL1-only entries and a private 2 MiB user window (`0x8000_0000..0x8020_0000`):
- **W^X enforcement**: `PT_LOAD` segments that are both writable and executable are rejected; code maps `FlagsUserRX` (`AP = EL0 RO`, `PXN = 1`, `UXN = 0`) and data/heap/stack map `FlagsUserRW` (`PXN = 1`, `UXN = 1`).
- **Stack & arguments**: 16 KiB stack (`0x8010_0000..0x8010_4000`) guarded by an unmapped page below, pre-populated with `argc` (`x0`) and `argv` (`x1`).
- **Context switch**: `sched` writes each task's `ttbr0` via `switchTTBR0` on context switch so concurrent EL0 processes never see each other's memory. `uaccess.go` walks the process's `rootL1` to validate every user pointer before reading or writing, returning `-EFAULT` on invalid/kernel/RO pointers.
- **Full teardown**: on `SYS_EXIT`, fault (`-11`), or `SYS_KILL`, all FDs close, all user PMM pages and page tables are freed (`mm.DestroyUserPageTable`), and `waitpid` waiters wake.

### Refcounted FD tables, `cwd`, sockets & 29 POSIX syscalls (`pkg/user/fd.go`, `socket.go`, `syscall.go`, `user/lib.h`)

Every `userProc` tracks a `cwd` string and 16 file descriptors (`MaxFDs = 16`) backed by a static pool of refcounted `openFile` entries so `dup2` and inherited pipe FDs close deterministically. `socketFile` implements `vfs.File` for `AF_INET` `SOCK_STREAM` (TCP) and `SOCK_DGRAM` (UDP) sockets so standard `sys_read`/`sys_write`/`sys_close` work seamlessly on sockets.

All **29** `SVC #0` syscalls follow the Linux AArch64 ABI (`x8` = syscall number, `x0..x5` = arguments, `x0` = return value or `-ERRNO`):

| Category | Syscalls (`x8` number) |
| :--- | :--- |
| **Files & Directories** | `SYS_GETCWD` (17), `SYS_DUP2` (24), `SYS_MKDIR` (34), `SYS_UNLINK` (35), `SYS_RENAME` (38), `SYS_CHDIR` (49), `SYS_OPEN` (56), `SYS_CLOSE` (57), `SYS_PIPE` (59), `SYS_GETDENTS` (61), `SYS_LSEEK` (62), `SYS_READ` (63), `SYS_WRITE` (64), `SYS_STAT` (80) |
| **Processes & Memory** | `SYS_EXIT` (93), `SYS_SLEEP` (101), `SYS_UPTIME` (102), `SYS_YIELD` (124), `SYS_KILL` (129), `SYS_GETPID` (172), `SYS_BRK` (214), `SYS_SPAWN` (220), `SYS_WAITPID` (260) |
| **Sockets & Networking** | `SYS_SOCKET` (198), `SYS_CONNECT` (203), `SYS_SENDTO` (206), `SYS_RECVFROM` (207), `SYS_HTTP_GET` (300), `SYS_DNS_RESOLVE` (301) |

### Interactive EL0 shell `/bin/ush` & `/bin/` utilities (`user/*.c`, `pkg/userbin/embed.go`)

Twelve freestanding C binaries compiled with `clang --target=aarch64-unknown-none` against `user/lib.h` (mini libc with `malloc` over `SYS_BRK`, `printf`/`dprintf`, and syscall wrappers) are embedded and installed into `/bin` at boot:
- `/bin/ush`: pure EL0 interactive shell (`ush:/path> ` and `ush -c "<cmd>"`) supporting built-ins (`cd`, `pwd`, `echo`, `help`, `exit`), `$PATH=/bin`, quotes, `$PWD`/`$PATH`/`$?`, `;`/`&&`, `<`/`>`/`>>`, and multi-stage pipelines via `sys_pipe` + `sys_dup2` + `sys_spawn` + `sys_waitpid`.
- `/bin/netcat`: EL0 POSIX socket client (`netcat [-u] <host> <port> [request_string]`) supporting TCP and UDP over `sys_dns_resolve` + `sys_socket` + `sys_connect`.
- Core utilities & tests: `/bin/ucat`, `/bin/uls`, `/bin/uwc`, `/bin/ugrep`, `/bin/sysinfo`, `/bin/httpget`, `/bin/proctest`, `/bin/hello`, `/bin/fib`, and `/bin/fault`.

Try it inside GoOS:

```sh
ucat /README.txt | uwc -l
/bin/ush -c "cd /proc && ucat version && uls /bin | uwc -l"
/bin/ush
netcat 127.0.0.1 80 "GET /proc/version HTTP/1.0\r\n\r\n"
```
