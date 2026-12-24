#include "lib.h"

static int copy_fd(int fd) {
    char buf[1024];
    for (;;) {
        int64_t n = sys_read(fd, buf, sizeof(buf));
        if (n < 0) {
            dprintf(2, "ucat: read error (%ld)\n", n);
            return 1;
        }
        if (n == 0) {
            return 0;
        }
        if (write_all(1, buf, (uint64_t)n) < 0) {
            return 1;
        }
    }
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    int rc = 0;
    if (argc <= 1) {
        rc = copy_fd(0);
        sys_exit(rc);
    }
    for (uint64_t i = 1; i < argc; i++) {
        if (strcmp(argv[i], "-") == 0) {
            if (copy_fd(0) != 0) {
                rc = 1;
            }
            continue;
        }
        int64_t fd = sys_open(argv[i], O_RDONLY);
        if (fd < 0) {
            dprintf(2, "ucat: %s: open failed (%ld)\n", argv[i], fd);
            rc = 1;
            continue;
        }
        if (copy_fd((int)fd) != 0) {
            rc = 1;
        }
        sys_close((int)fd);
    }
    sys_exit(rc);
}
