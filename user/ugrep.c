#include "lib.h"

static int grep_fd(int fd, const char *pattern, const char *prefix, int show_num, int invert) {
    char rbuf[512];
    char line[1024];
    int lpos = 0;
    uint64_t lineno = 0;
    int matches = 0;

    for (;;) {
        int64_t n = sys_read(fd, rbuf, sizeof(rbuf));
        if (n < 0) {
            return -1;
        }
        for (int64_t i = 0; i < n; i++) {
            char c = rbuf[i];
            if (c == '\n') {
                if (lpos > 0 && line[lpos - 1] == '\r') {
                    lpos--;
                }
                line[lpos] = '\0';
                lineno++;
                int hit = (strstr(line, pattern) != NULL);
                if (invert) hit = !hit;
                if (hit) {
                    if (prefix != NULL) printf("%s:", prefix);
                    if (show_num) printf("%lu:", lineno);
                    printf("%s\n", line);
                    matches++;
                }
                lpos = 0;
            } else if (lpos < (int)sizeof(line) - 1) {
                line[lpos++] = c;
            }
        }
        if (n == 0) {
            if (lpos > 0) {
                if (line[lpos - 1] == '\r') {
                    lpos--;
                }
                line[lpos] = '\0';
                lineno++;
                int hit = (strstr(line, pattern) != NULL);
                if (invert) hit = !hit;
                if (hit) {
                    if (prefix != NULL) printf("%s:", prefix);
                    if (show_num) printf("%lu:", lineno);
                    printf("%s\n", line);
                    matches++;
                }
            }
            break;
        }
    }
    return matches;
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    int show_num = 0;
    int invert = 0;
    uint64_t i = 1;

    while (i < argc && argv[i][0] == '-' && argv[i][1] != '\0') {
        for (const char *p = argv[i] + 1; *p != '\0'; p++) {
            if (*p == 'n') show_num = 1;
            else if (*p == 'v') invert = 1;
        }
        i++;
    }

    if (i >= argc) {
        dprintf(2, "usage: ugrep [-n] [-v] <pattern> [file...]\n");
        sys_exit(2);
    }

    const char *pattern = argv[i++];
    if (i >= argc) {
        int m = grep_fd(0, pattern, NULL, show_num, invert);
        if (m < 0) sys_exit(2);
        sys_exit(m > 0 ? 0 : 1);
    }

    int multi = (argc - i) > 1;
    int total_matches = 0;
    int had_err = 0;

    for (; i < argc; i++) {
        int64_t fd = sys_open(argv[i], O_RDONLY);
        if (fd < 0) {
            dprintf(2, "ugrep: %s: open failed (%ld)\n", argv[i], fd);
            had_err = 1;
            continue;
        }
        int m = grep_fd((int)fd, pattern, multi ? argv[i] : NULL, show_num, invert);
        sys_close((int)fd);
        if (m < 0) {
            had_err = 1;
        } else {
            total_matches += m;
        }
    }

    if (had_err) sys_exit(2);
    sys_exit(total_matches > 0 ? 0 : 1);
}
