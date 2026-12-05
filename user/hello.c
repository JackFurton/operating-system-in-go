#include "lib.h"

__attribute__((section(".text.start")))
void _start(void) {
    uint64_t pid = sys_getpid();
    uint64_t up = sys_uptime();

    uputs("[el0:/bin/hello] Hello from unprivileged EL0 userspace!\n");
    uputs("[el0:/bin/hello] PID=");
    uput_u64(pid);
    uputs(" uptime_ms=");
    uput_u64(up);
    uputs("\n");

    sys_sleep(20);
    uputs("[el0:/bin/hello] Woke up cleanly from SYS_SLEEP, exiting 0.\n");
    sys_exit(0);
}
