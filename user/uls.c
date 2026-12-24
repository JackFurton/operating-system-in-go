#include "lib.h"

static const char *type_label(uint32_t t) {
    switch (t) {
    case DT_DIR:  return "DIR ";
    case DT_FILE: return "FILE";
    case DT_CHAR: return "CHAR";
    case DT_PIPE: return "PIPE";
    default:      return "????";
    }
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    const char *path = ".";
    if (argc > 1 && argv != NULL && argv[1] != NULL && argv[1][0] != '\0') {
        path = argv[1];
    }

    user_stat_t st;
    int64_t sr = sys_stat(path, &st);
    if (sr < 0) {
        dprintf(2, "uls: %s: stat failed (%ld)\n", path, sr);
        sys_exit(1);
    }

    if (!st.is_dir) {
        printf("%s  %8lu  %s\n", type_label(st.type), st.size, path);
        sys_exit(0);
    }

    int64_t fd = sys_open(path, O_RDONLY);
    if (fd < 0) {
        dprintf(2, "uls: %s: open failed (%ld)\n", path, fd);
        sys_exit(1);
    }

    user_dirent_t ents[16];
    uint64_t total = 0;
    for (;;) {
        int64_t n = sys_getdents((int)fd, ents, sizeof(ents));
        if (n < 0) {
            dprintf(2, "uls: %s: getdents failed (%ld)\n", path, n);
            sys_close((int)fd);
            sys_exit(1);
        }
        if (n == 0) {
            break;
        }
        int64_t count = n / (int64_t)sizeof(user_dirent_t);
        for (int64_t i = 0; i < count; i++) {
            const char *suffix = (ents[i].type == DT_DIR) ? "/" : "";
            printf("%s  %8u  %s%s\n",
                type_label(ents[i].type),
                ents[i].size,
                ents[i].name,
                suffix);
            total++;
        }
    }

    sys_close((int)fd);
    if (total == 0) {
        printf("(empty)\n");
    }
    sys_exit(0);
}
