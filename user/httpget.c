#include "lib.h"

#define HTTP_BUF_SIZE 65536

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    if (argc < 2) {
        dprintf(2, "usage: httpget [-i] <url> | httpget --dns <host>\n");
        sys_exit(1);
    }

    if (strcmp(argv[1], "--dns") == 0) {
        if (argc < 3) {
            dprintf(2, "usage: httpget --dns <host>\n");
            sys_exit(1);
        }
        uint8_t ip[4];
        int64_t rc = sys_dns_resolve(argv[2], ip);
        if (rc < 0) {
            dprintf(2, "httpget: dns lookup failed for %s (%ld)\n", argv[2], rc);
            sys_exit(1);
        }
        printf("%s -> %u.%u.%u.%u\n", argv[2],
            (unsigned)ip[0], (unsigned)ip[1], (unsigned)ip[2], (unsigned)ip[3]);
        sys_exit(0);
    }

    int show_status = 0;
    const char *url = argv[1];
    if (strcmp(argv[1], "-i") == 0) {
        if (argc < 3) {
            dprintf(2, "usage: httpget [-i] <url>\n");
            sys_exit(1);
        }
        show_status = 1;
        url = argv[2];
    }

    char *buf = (char *)malloc(HTTP_BUF_SIZE);
    if (buf == NULL) {
        dprintf(2, "httpget: out of EL0 heap memory\n");
        sys_exit(1);
    }

    int64_t status = 0;
    int64_t n = sys_http_get(url, buf, HTTP_BUF_SIZE, &status);
    if (n < 0) {
        dprintf(2, "httpget: %s: failed (%ld)\n", url, n);
        sys_exit(1);
    }

    if (show_status) {
        printf("HTTP %ld (%ld bytes)\n", status, n);
    }
    if (n > 0) {
        write_all(1, buf, (uint64_t)n);
    }
    sys_exit(0);
}
