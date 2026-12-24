#include "lib.h"

typedef struct {
    uint64_t lines;
    uint64_t words;
    uint64_t bytes;
} wc_counts_t;

static int count_fd(int fd, wc_counts_t *out) {
    char buf[1024];
    int in_word = 0;
    out->lines = 0;
    out->words = 0;
    out->bytes = 0;

    for (;;) {
        int64_t n = sys_read(fd, buf, sizeof(buf));
        if (n < 0) {
            return -1;
        }
        if (n == 0) {
            return 0;
        }
        out->bytes += (uint64_t)n;
        for (int64_t i = 0; i < n; i++) {
            char c = buf[i];
            if (c == '\n') {
                out->lines++;
            }
            int ws = (c == ' ' || c == '\t' || c == '\n' || c == '\r');
            if (ws) {
                in_word = 0;
            } else if (!in_word) {
                in_word = 1;
                out->words++;
            }
        }
    }
}

static void print_counts(const wc_counts_t *c, int opt_l, int opt_w, int opt_c, const char *label) {
    int any = opt_l || opt_w || opt_c;
    if (!any) {
        if (label != NULL) {
            printf("%6lu %6lu %6lu %s\n", c->lines, c->words, c->bytes, label);
        } else {
            printf("%6lu %6lu %6lu\n", c->lines, c->words, c->bytes);
        }
        return;
    }
    int first = 1;
    if (opt_l) {
        printf("%lu", c->lines);
        first = 0;
    }
    if (opt_w) {
        if (!first) printf(" ");
        printf("%lu", c->words);
        first = 0;
    }
    if (opt_c) {
        if (!first) printf(" ");
        printf("%lu", c->bytes);
    }
    if (label != NULL) {
        printf(" %s", label);
    }
    printf("\n");
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    int opt_l = 0, opt_w = 0, opt_c = 0;
    uint64_t i = 1;
    while (i < argc && argv[i][0] == '-' && argv[i][1] != '\0') {
        for (const char *p = argv[i] + 1; *p != '\0'; p++) {
            if (*p == 'l') opt_l = 1;
            else if (*p == 'w') opt_w = 1;
            else if (*p == 'c') opt_c = 1;
        }
        i++;
    }

    if (i >= argc) {
        wc_counts_t c;
        if (count_fd(0, &c) != 0) {
            dprintf(2, "uwc: read stdin failed\n");
            sys_exit(1);
        }
        print_counts(&c, opt_l, opt_w, opt_c, NULL);
        sys_exit(0);
    }

    int rc = 0;
    uint64_t files = argc - i;
    wc_counts_t total = {0, 0, 0};

    for (; i < argc; i++) {
        int64_t fd = sys_open(argv[i], O_RDONLY);
        if (fd < 0) {
            dprintf(2, "uwc: %s: open failed (%ld)\n", argv[i], fd);
            rc = 1;
            continue;
        }
        wc_counts_t c;
        if (count_fd((int)fd, &c) != 0) {
            dprintf(2, "uwc: %s: read failed\n", argv[i]);
            rc = 1;
        } else {
            print_counts(&c, opt_l, opt_w, opt_c, argv[i]);
            total.lines += c.lines;
            total.words += c.words;
            total.bytes += c.bytes;
        }
        sys_close((int)fd);
    }

    if (files > 1) {
        print_counts(&total, opt_l, opt_w, opt_c, "total");
    }
    sys_exit(rc);
}
