#ifndef GOOS_USER_LIB_H
#define GOOS_USER_LIB_H

typedef unsigned char  uint8_t;
typedef signed char    int8_t;
typedef unsigned short uint16_t;
typedef short          int16_t;
typedef unsigned int   uint32_t;
typedef int            int32_t;
typedef unsigned long  uint64_t;
typedef long           int64_t;
typedef uint64_t       size_t;
typedef int64_t        ssize_t;

#ifndef NULL
#define NULL ((void *)0)
#endif

/* Linux AArch64-compatible POSIX syscall numbers (passed in x8). */
#define SYS_GETCWD      17
#define SYS_DUP2        24
#define SYS_MKDIR       34
#define SYS_UNLINK      35
#define SYS_RENAME      38
#define SYS_CHDIR       49
#define SYS_OPEN        56
#define SYS_CLOSE       57
#define SYS_PIPE        59
#define SYS_GETDENTS    61
#define SYS_LSEEK       62
#define SYS_READ        63
#define SYS_WRITE       64
#define SYS_STAT        80
#define SYS_EXIT        93
#define SYS_SLEEP       101
#define SYS_UPTIME      102
#define SYS_YIELD       124
#define SYS_KILL        129
#define SYS_GETPID      172
#define SYS_SOCKET      198
#define SYS_CONNECT     203
#define SYS_SENDTO      206
#define SYS_RECVFROM    207
#define SYS_BRK         214
#define SYS_SPAWN       220
#define SYS_WAITPID     260
#define SYS_HTTP_GET    300
#define SYS_DNS_RESOLVE 301

/* POSIX socket constants. */
#define AF_INET         2
#define SOCK_STREAM     1
#define SOCK_DGRAM      2
#define IPPROTO_IP      0
#define IPPROTO_TCP     6
#define IPPROTO_UDP     17

/* Open flags (matching pkg/vfs). */
#define O_RDONLY 0x000
#define O_WRONLY 0x001
#define O_RDWR   0x002
#define O_CREAT  0x040
#define O_TRUNC  0x200
#define O_APPEND 0x400

/* Seek whence values. */
#define SEEK_SET 0
#define SEEK_CUR 1
#define SEEK_END 2

/* Directory entry types (matching vfs.EntryType). */
#define DT_FILE 1
#define DT_DIR  2
#define DT_CHAR 3
#define DT_PIPE 4

/* POSIX errno values (syscalls return -ERRNO on failure). */
#define EPERM        1
#define ENOENT       2
#define ESRCH        3
#define EINTR        4
#define EIO          5
#define ENOEXEC      8
#define EBADF        9
#define ECHILD       10
#define EAGAIN       11
#define ENOMEM       12
#define EACCES       13
#define EFAULT       14
#define EEXIST       17
#define ENOTDIR      20
#define EISDIR       21
#define EINVAL       22
#define EMFILE       24
#define ENOSPC       28
#define ESPIPE       29
#define EROFS        30
#define EPIPE           32
#define ERANGE          34
#define ENAMETOOLONG    36
#define ENOSYS          38
#define ENOTEMPTY       39
#define ENOTSOCK        88
#define EDESTADDRREQ    89
#define EMSGSIZE        90
#define EPROTONOSUPPORT 93
#define EOPNOTSUPP      95
#define EAFNOSUPPORT    97
#define ENETUNREACH     101
#define ECONNRESET      104
#define EISCONN         106
#define ENOTCONN        107
#define ETIMEDOUT       110
#define ECONNREFUSED    111

typedef struct {
    uint64_t size;
    uint32_t is_dir;
    uint32_t type;
    uint64_t mtime;
} user_stat_t;

typedef struct {
    uint32_t type;
    uint32_t size;
    uint64_t mtime;
    char     name[48];
} user_dirent_t;

/*
 * Fixed 8-byte IPv4 socket address passed to sys_connect / sys_sendto / sys_recvfrom:
 *   - family: AF_INET (2), host byte order (little-endian on AArch64)
 *   - port:   TCP/UDP port in NETWORK BYTE ORDER (big-endian; use htons(port))
 *   - ip[4]:  IPv4 octets in network order, e.g. {10, 0, 2, 2}
 */
typedef struct {
    uint16_t family;
    uint16_t port;
    uint8_t  ip[4];
} user_sockaddr_in_t;

static inline uint16_t htons(uint16_t v) {
    return (uint16_t)((v << 8) | (v >> 8));
}

static inline uint16_t ntohs(uint16_t v) {
    return htons(v);
}

/* --- Raw AArch64 SVC #0 syscall primitives --- */

static inline int64_t syscall3(uint64_t num, uint64_t a0, uint64_t a1, uint64_t a2) {
    register uint64_t x0 __asm__("x0") = a0;
    register uint64_t x1 __asm__("x1") = a1;
    register uint64_t x2 __asm__("x2") = a2;
    register uint64_t x8 __asm__("x8") = num;
    __asm__ volatile("svc #0" : "+r"(x0) : "r"(x1), "r"(x2), "r"(x8) : "memory");
    return (int64_t)x0;
}

static inline int64_t syscall4(uint64_t num, uint64_t a0, uint64_t a1, uint64_t a2, uint64_t a3) {
    register uint64_t x0 __asm__("x0") = a0;
    register uint64_t x1 __asm__("x1") = a1;
    register uint64_t x2 __asm__("x2") = a2;
    register uint64_t x3 __asm__("x3") = a3;
    register uint64_t x8 __asm__("x8") = num;
    __asm__ volatile("svc #0" : "+r"(x0) : "r"(x1), "r"(x2), "r"(x3), "r"(x8) : "memory");
    return (int64_t)x0;
}

static inline int64_t syscall6(uint64_t num, uint64_t a0, uint64_t a1, uint64_t a2,
                               uint64_t a3, uint64_t a4, uint64_t a5) {
    register uint64_t x0 __asm__("x0") = a0;
    register uint64_t x1 __asm__("x1") = a1;
    register uint64_t x2 __asm__("x2") = a2;
    register uint64_t x3 __asm__("x3") = a3;
    register uint64_t x4 __asm__("x4") = a4;
    register uint64_t x5 __asm__("x5") = a5;
    register uint64_t x8 __asm__("x8") = num;
    __asm__ volatile("svc #0"
        : "+r"(x0)
        : "r"(x1), "r"(x2), "r"(x3), "r"(x4), "r"(x5), "r"(x8)
        : "memory");
    return (int64_t)x0;
}

/* --- Syscall wrappers --- */

/* Copies NUL-terminated cwd into buf; returns bytes written (incl. NUL) or -ERRNO. */
static inline int64_t sys_getcwd(char *buf, uint64_t size) {
    return syscall3(SYS_GETCWD, (uint64_t)buf, size, 0);
}

static inline int64_t sys_chdir(const char *path) {
    return syscall3(SYS_CHDIR, (uint64_t)path, 0, 0);
}

static inline int64_t sys_socket(int domain, int type, int protocol) {
    return syscall3(SYS_SOCKET, (uint64_t)domain, (uint64_t)type, (uint64_t)protocol);
}

static inline int64_t sys_connect(int fd, const user_sockaddr_in_t *addr, uint64_t addrlen) {
    return syscall3(SYS_CONNECT, (uint64_t)fd, (uint64_t)addr, addrlen);
}

static inline int64_t sys_sendto(int fd, const void *buf, uint64_t len, uint64_t flags,
                                 const user_sockaddr_in_t *addr, uint64_t addrlen) {
    return syscall6(SYS_SENDTO, (uint64_t)fd, (uint64_t)buf, len, flags, (uint64_t)addr, addrlen);
}

static inline int64_t sys_recvfrom(int fd, void *buf, uint64_t len, uint64_t flags,
                                   user_sockaddr_in_t *src_addr, uint32_t *addrlen) {
    return syscall6(SYS_RECVFROM, (uint64_t)fd, (uint64_t)buf, len, flags, (uint64_t)src_addr, (uint64_t)addrlen);
}

static inline int64_t sys_read(int fd, void *buf, uint64_t len) {
    return syscall3(SYS_READ, (uint64_t)fd, (uint64_t)buf, len);
}

static inline int64_t sys_write(int fd, const void *buf, uint64_t len) {
    return syscall3(SYS_WRITE, (uint64_t)fd, (uint64_t)buf, len);
}

static inline int64_t sys_open(const char *path, int flags) {
    return syscall3(SYS_OPEN, (uint64_t)path, (uint64_t)flags, 0);
}

static inline int64_t sys_close(int fd) {
    return syscall3(SYS_CLOSE, (uint64_t)fd, 0, 0);
}

static inline int64_t sys_lseek(int fd, int64_t offset, int whence) {
    return syscall3(SYS_LSEEK, (uint64_t)fd, (uint64_t)offset, (uint64_t)whence);
}

static inline int64_t sys_stat(const char *path, user_stat_t *st) {
    return syscall3(SYS_STAT, (uint64_t)path, (uint64_t)st, 0);
}

static inline int64_t sys_getdents(int fd, user_dirent_t *buf, uint64_t len) {
    return syscall3(SYS_GETDENTS, (uint64_t)fd, (uint64_t)buf, len);
}

static inline int64_t sys_mkdir(const char *path) {
    return syscall3(SYS_MKDIR, (uint64_t)path, 0, 0);
}

static inline int64_t sys_unlink(const char *path) {
    return syscall3(SYS_UNLINK, (uint64_t)path, 0, 0);
}

static inline int64_t sys_rename(const char *oldpath, const char *newpath) {
    return syscall3(SYS_RENAME, (uint64_t)oldpath, (uint64_t)newpath, 0);
}

static inline int64_t sys_pipe(int32_t fds[2]) {
    return syscall3(SYS_PIPE, (uint64_t)fds, 0, 0);
}

static inline int64_t sys_dup2(int oldfd, int newfd) {
    return syscall3(SYS_DUP2, (uint64_t)oldfd, (uint64_t)newfd, 0);
}

static inline int64_t sys_spawn(const char *path, char *const argv[], const int32_t fds[3]) {
    return syscall3(SYS_SPAWN, (uint64_t)path, (uint64_t)argv, (uint64_t)fds);
}

static inline int64_t sys_waitpid(int64_t pid, int64_t *status) {
    return syscall3(SYS_WAITPID, (uint64_t)pid, (uint64_t)status, 0);
}

static inline int64_t sys_kill(int64_t pid, int sig) {
    return syscall3(SYS_KILL, (uint64_t)pid, (uint64_t)sig, 0);
}

static inline int64_t sys_http_get(const char *url, void *buf, uint64_t buflen, int64_t *status_out) {
    return syscall4(SYS_HTTP_GET, (uint64_t)url, (uint64_t)buf, buflen, (uint64_t)status_out);
}

static inline int64_t sys_dns_resolve(const char *host, uint8_t ip_out[4]) {
    return syscall3(SYS_DNS_RESOLVE, (uint64_t)host, (uint64_t)ip_out, 0);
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

/* --- Mini libc memory & string helpers --- */

void *memcpy(void *dst, const void *src, size_t n) {
    unsigned char *d = (unsigned char *)dst;
    const unsigned char *s = (const unsigned char *)src;
    for (size_t i = 0; i < n; i++) {
        d[i] = s[i];
        __asm__ volatile("" ::: "memory");
    }
    return dst;
}

void *memset(void *dst, int c, size_t n) {
    unsigned char *d = (unsigned char *)dst;
    unsigned char v = (unsigned char)c;
    for (size_t i = 0; i < n; i++) {
        d[i] = v;
        __asm__ volatile("" ::: "memory");
    }
    return dst;
}

static inline size_t strlen(const char *s) {
    size_t n = 0;
    while (s[n] != '\0') {
        n++;
    }
    return n;
}

static inline int strcmp(const char *a, const char *b) {
    while (*a != '\0' && *a == *b) {
        a++;
        b++;
    }
    return (int)(unsigned char)*a - (int)(unsigned char)*b;
}

static inline int strncmp(const char *a, const char *b, size_t n) {
    for (size_t i = 0; i < n; i++) {
        if (a[i] != b[i] || a[i] == '\0') {
            return (int)(unsigned char)a[i] - (int)(unsigned char)b[i];
        }
    }
    return 0;
}

static inline const char *strchr(const char *s, int c) {
    char target = (char)c;
    while (*s != '\0') {
        if (*s == target) {
            return s;
        }
        s++;
    }
    return target == '\0' ? s : NULL;
}

static inline const char *strstr(const char *haystack, const char *needle) {
    if (*needle == '\0') {
        return haystack;
    }
    for (const char *h = haystack; *h != '\0'; h++) {
        const char *p = h;
        const char *q = needle;
        while (*p != '\0' && *q != '\0' && *p == *q) {
            p++;
            q++;
        }
        if (*q == '\0') {
            return h;
        }
    }
    return NULL;
}

static inline char *itoa(int64_t val, char *buf, int base) {
    static const char digits[] = "0123456789abcdef";
    if (base < 2 || base > 16) {
        buf[0] = '\0';
        return buf;
    }
    char tmp[68];
    int pos = 0;
    int neg = 0;
    uint64_t u;
    if (val < 0 && base == 10) {
        neg = 1;
        u = (uint64_t)(-(val + 1)) + 1;
    } else {
        u = (uint64_t)val;
    }
    if (u == 0) {
        tmp[pos++] = '0';
    } else {
        while (u > 0) {
            tmp[pos++] = digits[u % (uint64_t)base];
            u /= (uint64_t)base;
        }
    }
    int out = 0;
    if (neg) {
        buf[out++] = '-';
    }
    while (pos > 0) {
        buf[out++] = tmp[--pos];
    }
    buf[out] = '\0';
    return buf;
}

static inline int64_t atoi(const char *s) {
    while (*s == ' ' || *s == '\t' || *s == '\n' || *s == '\r') {
        s++;
    }
    int neg = 0;
    if (*s == '-') {
        neg = 1;
        s++;
    } else if (*s == '+') {
        s++;
    }
    int64_t v = 0;
    while (*s >= '0' && *s <= '9') {
        v = v * 10 + (*s - '0');
        s++;
    }
    return neg ? -v : v;
}

/* --- Bump allocator over SYS_BRK --- */

static uint64_t _goos_heap_cur = 0;
static uint64_t _goos_heap_end = 0;

static inline void *malloc(size_t size) {
    if (size == 0) {
        size = 16;
    }
    size = (size + 15UL) & ~15UL;
    if (_goos_heap_cur == 0) {
        uint64_t base = (uint64_t)sys_brk(NULL);
        if (base == 0) {
            return NULL;
        }
        _goos_heap_cur = base;
        _goos_heap_end = base;
    }
    if (_goos_heap_cur + size < _goos_heap_cur) {
        return NULL;
    }
    if (_goos_heap_cur + size > _goos_heap_end) {
        uint64_t need = (_goos_heap_cur + size + 4095UL) & ~4095UL;
        uint64_t got = (uint64_t)sys_brk((void *)need);
        if (got < _goos_heap_cur + size) {
            return NULL;
        }
        _goos_heap_end = got;
    }
    void *ptr = (void *)_goos_heap_cur;
    _goos_heap_cur += size;
    return ptr;
}

static inline void free(void *ptr) {
    (void)ptr;
}

/* --- Buffered I/O & formatted output (puts, dprintf, printf) --- */

static inline int64_t write_all(int fd, const void *buf, uint64_t len) {
    const uint8_t *p = (const uint8_t *)buf;
    uint64_t off = 0;
    while (off < len) {
        int64_t n = sys_write(fd, p + off, len - off);
        if (n <= 0) {
            return (off > 0) ? (int64_t)off : n;
        }
        off += (uint64_t)n;
    }
    return (int64_t)off;
}

static inline void uputs(const char *s) {
    write_all(1, s, strlen(s));
}

static inline int puts(const char *s) {
    write_all(1, s, strlen(s));
    write_all(1, "\n", 1);
    return 0;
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
    write_all(1, &buf[pos], (uint64_t)(24 - pos));
}

typedef struct {
    int  fd;
    char buf[256];
    int  len;
    int  total;
} _fmt_out_t;

static inline void _fmt_flush(_fmt_out_t *o) {
    if (o->len > 0) {
        write_all(o->fd, o->buf, (uint64_t)o->len);
        o->len = 0;
    }
}

static inline void _fmt_putc(_fmt_out_t *o, char c) {
    o->buf[o->len++] = c;
    o->total++;
    if (o->len == (int)sizeof(o->buf)) {
        _fmt_flush(o);
    }
}

static inline void _fmt_puts_pad(_fmt_out_t *o, const char *s, int width, char pad, int left) {
    int slen = (int)strlen(s);
    if (!left) {
        for (int i = slen; i < width; i++) {
            _fmt_putc(o, pad);
        }
    }
    for (int i = 0; i < slen; i++) {
        _fmt_putc(o, s[i]);
    }
    if (left) {
        for (int i = slen; i < width; i++) {
            _fmt_putc(o, ' ');
        }
    }
}

static inline void _fmt_uint(_fmt_out_t *o, uint64_t v, uint64_t base, int upper, int width, char pad, int left) {
    const char *digits = upper ? "0123456789ABCDEF" : "0123456789abcdef";
    char tmp[64];
    int pos = 0;
    if (v == 0) {
        tmp[pos++] = '0';
    } else {
        while (v > 0) {
            tmp[pos++] = digits[v % base];
            v /= base;
        }
    }
    int ndigits = pos;
    if (!left) {
        for (int i = ndigits; i < width; i++) {
            _fmt_putc(o, pad);
        }
    }
    while (pos > 0) {
        _fmt_putc(o, tmp[--pos]);
    }
    if (left) {
        for (int i = ndigits; i < width; i++) {
            _fmt_putc(o, ' ');
        }
    }
}

static inline void _fmt_int(_fmt_out_t *o, int64_t v, int width, char pad, int left) {
    char tmp[32];
    int pos = 0;
    int neg = 0;
    uint64_t u;
    if (v < 0) {
        neg = 1;
        u = (uint64_t)(-(v + 1)) + 1;
    } else {
        u = (uint64_t)v;
    }
    if (u == 0) {
        tmp[pos++] = '0';
    } else {
        while (u > 0) {
            tmp[pos++] = (char)('0' + (u % 10));
            u /= 10;
        }
    }
    int total = pos + (neg ? 1 : 0);
    if (!left) {
        if (neg && pad == '0') {
            _fmt_putc(o, '-');
            neg = 0;
        }
        for (int i = total; i < width; i++) {
            _fmt_putc(o, pad);
        }
    }
    if (neg) {
        _fmt_putc(o, '-');
    }
    while (pos > 0) {
        _fmt_putc(o, tmp[--pos]);
    }
    if (left) {
        for (int i = total; i < width; i++) {
            _fmt_putc(o, ' ');
        }
    }
}

static inline int vdprintf(int fd, const char *fmt, __builtin_va_list ap) {
    _fmt_out_t o;
    o.fd = fd;
    o.len = 0;
    o.total = 0;

    for (const char *p = fmt; *p != '\0'; p++) {
        if (*p != '%') {
            _fmt_putc(&o, *p);
            continue;
        }
        p++;
        if (*p == '\0') {
            break;
        }
        if (*p == '%') {
            _fmt_putc(&o, '%');
            continue;
        }
        int left = 0;
        char pad = ' ';
        if (*p == '-') {
            left = 1;
            p++;
        }
        if (*p == '0' && !left) {
            pad = '0';
            p++;
        }
        int width = 0;
        while (*p >= '0' && *p <= '9') {
            width = width * 10 + (*p - '0');
            p++;
        }
        int is_long = 0;
        while (*p == 'l') {
            is_long = 1;
            p++;
        }
        char spec = *p;
        if (spec == '\0') {
            break;
        }
        switch (spec) {
        case 's': {
            const char *s = __builtin_va_arg(ap, const char *);
            if (s == NULL) {
                s = "(null)";
            }
            _fmt_puts_pad(&o, s, width, pad, left);
            break;
        }
        case 'c': {
            char c = (char)__builtin_va_arg(ap, int);
            _fmt_putc(&o, c);
            break;
        }
        case 'd':
        case 'i': {
            int64_t v = is_long ? __builtin_va_arg(ap, int64_t) : (int64_t)__builtin_va_arg(ap, int);
            _fmt_int(&o, v, width, pad, left);
            break;
        }
        case 'u': {
            uint64_t v = is_long ? __builtin_va_arg(ap, uint64_t) : (uint64_t)__builtin_va_arg(ap, unsigned int);
            _fmt_uint(&o, v, 10, 0, width, pad, left);
            break;
        }
        case 'x': {
            uint64_t v = is_long ? __builtin_va_arg(ap, uint64_t) : (uint64_t)__builtin_va_arg(ap, unsigned int);
            _fmt_uint(&o, v, 16, 0, width, pad, left);
            break;
        }
        case 'X': {
            uint64_t v = is_long ? __builtin_va_arg(ap, uint64_t) : (uint64_t)__builtin_va_arg(ap, unsigned int);
            _fmt_uint(&o, v, 16, 1, width, pad, left);
            break;
        }
        case 'p': {
            uint64_t v = (uint64_t)__builtin_va_arg(ap, void *);
            _fmt_putc(&o, '0');
            _fmt_putc(&o, 'x');
            _fmt_uint(&o, v, 16, 0, width ? width : 16, '0', 0);
            break;
        }
        default:
            _fmt_putc(&o, '%');
            _fmt_putc(&o, spec);
            break;
        }
    }
    _fmt_flush(&o);
    return o.total;
}

static inline int dprintf(int fd, const char *fmt, ...) {
    __builtin_va_list ap;
    __builtin_va_start(ap, fmt);
    int r = vdprintf(fd, fmt, ap);
    __builtin_va_end(ap);
    return r;
}

static inline int printf(const char *fmt, ...) {
    __builtin_va_list ap;
    __builtin_va_start(ap, fmt);
    int r = vdprintf(1, fmt, ap);
    __builtin_va_end(ap);
    return r;
}

#endif
