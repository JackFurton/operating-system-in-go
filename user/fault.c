#include "lib.h"

__attribute__((section(".text.start")))
void _start(void) {
    uputs("[el0:/bin/fault] Attempting illegal EL0 read of kernel RAM (0x40100000)...\n");
    volatile uint64_t *kernel_ptr = (volatile uint64_t *)0x40100000UL;
    uint64_t leaked = *kernel_ptr;
    // Unreachable if EL0 MMU isolation works.
    uputs("[el0:/bin/fault] ERROR: read succeeded: ");
    uput_u64(leaked);
    uputs("\n");
    sys_exit(1);
}
