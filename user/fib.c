#include "lib.h"

__attribute__((section(".text.start")))
void _start(void) {
    uputs("[el0:/bin/fib] Fibonacci F(0..15) computed in EL0: ");
    uint64_t a = 0, b = 1;
    for (int i = 0; i <= 15; i++) {
        if (i > 0) {
            uputs(" ");
        }
        uput_u64(a);
        uint64_t next = a + b;
        a = b;
        b = next;
        if (i == 7) {
            sys_yield();
        }
    }
    uputs("\n");
    sys_exit(0);
}
