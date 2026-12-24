#include "lib.h"

static int read_proc_file(const char *path, char *buf, uint64_t cap) {
    int64_t fd = sys_open(path, O_RDONLY);
    if (fd < 0) {
        return -1;
    }
    uint64_t total = 0;
    while (total + 1 < cap) {
        int64_t n = sys_read((int)fd, buf + total, cap - 1 - total);
        if (n <= 0) {
            break;
        }
        total += (uint64_t)n;
    }
    buf[total] = '\0';
    sys_close((int)fd);
    return (int)total;
}

static void print_section(const char *title, const char *path) {
    char buf[1024];
    printf("--- %s (%s) ---\n", title, path);
    int n = read_proc_file(path, buf, sizeof(buf));
    if (n < 0) {
        printf("  (unavailable)\n");
        return;
    }
    write_all(1, buf, (uint64_t)n);
    if (n > 0 && buf[n - 1] != '\n') {
        printf("\n");
    }
}

__attribute__((section(".text.start")))
void _start(void) {
    printf("=== GoOS EL0 System Information ===\n");
    printf("PID: %lu  Uptime: %lu ms\n\n", sys_getpid(), sys_uptime());
    print_section("Kernel Version", "/proc/version");
    printf("\n");
    print_section("Memory Info", "/proc/meminfo");
    printf("\n");
    print_section("SMP CPU Info", "/proc/cpuinfo");
    sys_exit(0);
}
