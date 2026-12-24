#include "lib.h"

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    uint64_t pid = sys_getpid();
    uint64_t up = sys_uptime();

    uputs("[el0:/bin/hello] Hello from unprivileged EL0 userspace!\n");
    uputs("[el0:/bin/hello] PID=");
    uput_u64(pid);
    uputs(" uptime_ms=");
    uput_u64(up);
    uputs("\n");

    if (argc > 0 && argv != (char **)0) {
        uputs("[el0:/bin/hello] argc=");
        uput_u64(argc);
        for (uint64_t i = 0; i < argc; i++) {
            uputs(" arg=");
            uputs(argv[i]);
        }
        uputs("\n");
    }

    // Exercise dynamic EL0 heap via SYS_BRK (grow 4 KiB, write/read verify, shrink).
    uint64_t base = (uint64_t)sys_brk((void *)0);
    uint64_t grown = (uint64_t)sys_brk((void *)(base + 4096));
    if (base == 0 || grown != base + 4096) {
        uputs("[el0:/bin/hello] ERROR: sys_brk grow failed\n");
        sys_exit(1);
    }
    volatile uint64_t *heap = (volatile uint64_t *)base;
    heap[0] = 0xCAFEBABE12345678UL;
    heap[511] = 0x1122334455667788UL;
    if (heap[0] != 0xCAFEBABE12345678UL || heap[511] != 0x1122334455667788UL) {
        uputs("[el0:/bin/hello] ERROR: heap readback mismatch\n");
        sys_exit(1);
    }
    uint64_t shrunk = (uint64_t)sys_brk((void *)base);
    if (shrunk != base) {
        uputs("[el0:/bin/hello] ERROR: sys_brk shrink failed\n");
        sys_exit(1);
    }

    // Verify SysWrite rejects overflow/kernel/unmapped user pointers with -EFAULT (-14).
    if (sys_write(1, (const char *)0xFFFFFFFFFFFFF800UL, 4096) != -14) {
        uputs("[el0:/bin/hello] ERROR: overflow sys_write did not return -EFAULT\n");
        sys_exit(2);
    }
    if (sys_write(1, (const char *)0x800F0000UL, 64) != -14) {
        uputs("[el0:/bin/hello] ERROR: unmapped sys_write did not return -EFAULT\n");
        sys_exit(3);
    }
    if (sys_write(1, (const char *)0x40100000UL, 8) != -14) {
        uputs("[el0:/bin/hello] ERROR: kernel-ptr sys_write did not return -EFAULT\n");
        sys_exit(4);
    }

    sys_sleep(20);
    uputs("[el0:/bin/hello] Woke up cleanly from SYS_SLEEP, exiting 0.\n");
    sys_exit(0);
}
