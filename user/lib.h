#ifndef GOOS_USER_LIB_H
#define GOOS_USER_LIB_H

typedef unsigned long uint64_t;
typedef long int64_t;

#define SYS_WRITE  64
#define SYS_EXIT   93
#define SYS_SLEEP  101
#define SYS_UPTIME 102
#define SYS_YIELD  124
#define SYS_GETPID 172
#define SYS_BRK    214

static inline int64_t syscall3(uint64_t num, uint64_t a0, uint64_t a1, uint64_t a2) {
    register uint64_t x0 __asm__("x0") = a0;
    register uint64_t x1 __asm__("x1") = a1;
    register uint64_t x2 __asm__("x2") = a2;
    register uint64_t x8 __asm__("x8") = num;
    __asm__ volatile("svc #0" : "+r"(x0) : "r"(x1), "r"(x2), "r"(x8) : "memory");
    return (int64_t)x0;
}

static inline int64_t sys_write(int fd, const char *buf, uint64_t len) {
    return syscall3(SYS_WRITE, (uint64_t)fd, (uint64_t)buf, len);
}

static inline void sys_exit(int code) {
    syscall3(SYS_EXIT, (uint64_t)code, 0, 0);
    for (;;) {}
}

static inline uint64_t sys_getpid(void) {
    return (uint64_t)syscall3(SYS_GETPID, 0, 0, 0);
}

static inline uint64_t sys_uptime(void) {
    return (uint64_t)syscall3(SYS_UPTIME, 0, 0, 0);
}

static inline void sys_yield(void) {
    syscall3(SYS_YIELD, 0, 0, 0);
}

static inline void sys_sleep(uint64_t ms) {
    syscall3(SYS_SLEEP, ms, 0, 0);
}

static inline void *sys_brk(void *addr) {
    return (void *)syscall3(SYS_BRK, (uint64_t)addr, 0, 0);
}

static inline void uputs(const char *s) {
    uint64_t n = 0;
    while (s[n] != '\0') {
        n++;
    }
    sys_write(1, s, n);
}

static inline void uput_u64(uint64_t v) {
    char buf[24];
    int pos = 24;
    if (v == 0) {
        buf[--pos] = '0';
    } else {
        while (v > 0) {
            buf[--pos] = (char)('0' + (v % 10));
            v /= 10;
        }
    }
    sys_write(1, &buf[pos], (uint64_t)(24 - pos));
}

#endif
