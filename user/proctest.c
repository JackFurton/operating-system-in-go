#include "lib.h"

static void fail(const char *msg, int64_t got) {
    dprintf(2, "[proctest] FAIL: %s (got=%ld)\n", msg, got);
    sys_exit(1);
}

static int run_capture(const char *path, char *const argv[], char *outbuf, uint64_t outcap, int64_t *status_out) {
    int32_t out_p[2];
    if (sys_pipe(out_p) != 0) {
        return -1;
    }
    int32_t fds[3] = {-1, out_p[1], -1};
    int64_t cpid = sys_spawn(path, argv, fds);
    if (cpid <= 0) {
        sys_close(out_p[0]);
        sys_close(out_p[1]);
        return -1;
    }
    sys_close(out_p[1]);

    uint64_t outlen = 0;
    while (outlen + 1 < outcap) {
        int64_t nr = sys_read(out_p[0], outbuf + outlen, outcap - 1 - outlen);
        if (nr <= 0) break;
        outlen += (uint64_t)nr;
    }
    /* Drain any remaining bytes so child never blocks on pipe write. */
    char drain[64];
    while (sys_read(out_p[0], drain, sizeof(drain)) > 0) {}
    outbuf[outlen] = '\0';
    sys_close(out_p[0]);

    int64_t st = -999;
    int64_t wr = sys_waitpid(cpid, &st);
    if (wr != cpid) {
        return -1;
    }
    if (status_out != NULL) {
        *status_out = st;
    }
    return (int)outlen;
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    uint64_t mypid = sys_getpid();
    printf("[proctest] Starting EL0 POSIX syscall & process test suite (PID=%lu)\n", mypid);

    /* 1. Filesystem syscalls: mkdir, open/write/close, lseek, read, stat, rename, append, getdents, unlink */
    const char *dir = "/tmp_proctest";
    const char *f1  = "/tmp_proctest/a.txt";
    const char *f2  = "/tmp_proctest/b.txt";

    /* Clean any leftovers from previous interrupted runs */
    sys_unlink(f1);
    sys_unlink(f2);
    sys_unlink(dir);

    int64_t r = sys_mkdir(dir);
    if (r != 0) fail("sys_mkdir", r);

    int64_t fd = sys_open(f1, O_CREAT | O_WRONLY | O_TRUNC);
    if (fd < 0) fail("sys_open O_CREAT|O_WRONLY|O_TRUNC", fd);

    const char *msg = "Hello POSIX EL0!";
    uint64_t mlen = strlen(msg);
    r = sys_write((int)fd, msg, mlen);
    if (r != (int64_t)mlen) fail("sys_write file", r);
    r = sys_close((int)fd);
    if (r != 0) fail("sys_close write fd", r);

    user_stat_t st;
    r = sys_stat(f1, &st);
    if (r != 0 || st.size != mlen || st.is_dir != 0) fail("sys_stat file", r);

    user_stat_t dst;
    r = sys_stat(dir, &dst);
    if (r != 0 || dst.is_dir != 1) fail("sys_stat dir", r);

    r = sys_rename(f1, f2);
    if (r != 0) fail("sys_rename", r);

    /* Append + lseek + readback */
    fd = sys_open(f2, O_WRONLY | O_APPEND);
    if (fd < 0) fail("sys_open O_APPEND", fd);
    const char *tail = " +append";
    r = sys_write((int)fd, tail, strlen(tail));
    if (r != (int64_t)strlen(tail)) fail("sys_write append", r);
    sys_close((int)fd);

    fd = sys_open(f2, O_RDONLY);
    if (fd < 0) fail("sys_open O_RDONLY", fd);
    r = sys_lseek((int)fd, 6, SEEK_SET);
    if (r != 6) fail("sys_lseek SEEK_SET", r);
    char rbuf[64];
    r = sys_read((int)fd, rbuf, 5);
    if (r != 5 || strncmp(rbuf, "POSIX", 5) != 0) fail("sys_read after lseek", r);
    r = sys_lseek((int)fd, 0, SEEK_END);
    if (r != (int64_t)(mlen + strlen(tail))) fail("sys_lseek SEEK_END", r);
    sys_close((int)fd);

    /* Directory listing via sys_open + sys_getdents */
    int64_t dfd = sys_open(dir, O_RDONLY);
    if (dfd < 0) fail("sys_open dir", dfd);
    user_dirent_t dents[8];
    int64_t dn = sys_getdents((int)dfd, dents, sizeof(dents));
    if (dn != (int64_t)sizeof(user_dirent_t) || strcmp(dents[0].name, "b.txt") != 0) {
        sys_close((int)dfd);
        fail("sys_getdents", dn);
    }
    sys_close((int)dfd);

    r = sys_unlink(f2);
    if (r != 0) fail("sys_unlink file", r);
    r = sys_unlink(dir);
    if (r != 0) fail("sys_unlink dir", r);
    printf("[proctest] [OK] fs syscalls (mkdir/open/write/stat/rename/append/lseek/read/getdents/unlink)\n");

    /* 2. sys_pipe + sys_dup2 direct test */
    int32_t dp[2];
    r = sys_pipe(dp);
    if (r != 0) fail("sys_pipe dup2", r);
    int64_t dupfd = sys_dup2(dp[1], 9);
    if (dupfd != 9) fail("sys_dup2 -> 9", dupfd);
    sys_close(dp[1]); /* original write end closed; fd 9 keeps pipe write end open! */
    const char *dup_msg = "dup2-ok";
    r = sys_write(9, dup_msg, strlen(dup_msg));
    if (r != (int64_t)strlen(dup_msg)) fail("sys_write dup2 fd 9", r);
    sys_close(9); /* now EOF should reach reader */
    char dbuf[32];
    r = sys_read(dp[0], dbuf, sizeof(dbuf) - 1);
    if (r != (int64_t)strlen(dup_msg)) fail("sys_read dup2 pipe", r);
    dbuf[r] = '\0';
    if (strcmp(dbuf, dup_msg) != 0) fail("dup2 payload mismatch", -1);
    r = sys_read(dp[0], dbuf, sizeof(dbuf));
    if (r != 0) fail("dup2 pipe EOF expected", r);
    sys_close(dp[0]);
    printf("[proctest] [OK] pipe + dup2 refcounted close + EOF\n");

    /* 3. sys_pipe + sys_spawn(/bin/uwc -l) + sys_waitpid */
    int32_t in_p[2], out_p[2];
    if (sys_pipe(in_p) != 0) fail("sys_pipe in_p", -1);
    if (sys_pipe(out_p) != 0) fail("sys_pipe out_p", -1);

    char *uwc_argv[] = {"/bin/uwc", "-l", NULL};
    int32_t uwc_fds[3] = {in_p[0], out_p[1], -1};
    int64_t cpid = sys_spawn("/bin/uwc", uwc_argv, uwc_fds);
    if (cpid <= 0) fail("sys_spawn /bin/uwc", cpid);

    /* Close child ends in parent so EOF propagates cleanly */
    sys_close(in_p[0]);
    sys_close(out_p[1]);

    const char *lines = "line1\nline2\nline3\n";
    if (write_all(in_p[1], lines, strlen(lines)) != (int64_t)strlen(lines)) {
        fail("write_all to uwc pipe", -1);
    }
    sys_close(in_p[1]);

    char outbuf[64];
    uint64_t outlen = 0;
    while (outlen + 1 < sizeof(outbuf)) {
        int64_t nr = sys_read(out_p[0], outbuf + outlen, sizeof(outbuf) - 1 - outlen);
        if (nr <= 0) break;
        outlen += (uint64_t)nr;
    }
    outbuf[outlen] = '\0';
    sys_close(out_p[0]);

    int64_t status = -999;
    int64_t wr = sys_waitpid(cpid, &status);
    if (wr != cpid || status != 0) fail("sys_waitpid /bin/uwc", status);
    if (atoi(outbuf) != 3) fail("uwc -l expected 3", atoi(outbuf));
    printf("[proctest] [OK] pipe + spawn(/bin/uwc -l, PID=%ld) -> lines=%ld + waitpid(0)\n",
        cpid, atoi(outbuf));

    /* 4. sys_pipe + sys_spawn(/bin/ucat) + sys_waitpid round-trip */
    if (sys_pipe(in_p) != 0) fail("sys_pipe ucat in", -1);
    if (sys_pipe(out_p) != 0) fail("sys_pipe ucat out", -1);

    char *ucat_argv[] = {"/bin/ucat", NULL};
    int32_t ucat_fds[3] = {in_p[0], out_p[1], -1};
    cpid = sys_spawn("/bin/ucat", ucat_argv, ucat_fds);
    if (cpid <= 0) fail("sys_spawn /bin/ucat", cpid);
    sys_close(in_p[0]);
    sys_close(out_p[1]);

    const char *echo_msg = "EL0-pipe-roundtrip-OK";
    write_all(in_p[1], echo_msg, strlen(echo_msg));
    sys_close(in_p[1]);

    outlen = 0;
    while (outlen + 1 < sizeof(outbuf)) {
        int64_t nr = sys_read(out_p[0], outbuf + outlen, sizeof(outbuf) - 1 - outlen);
        if (nr <= 0) break;
        outlen += (uint64_t)nr;
    }
    outbuf[outlen] = '\0';
    sys_close(out_p[0]);

    status = -999;
    wr = sys_waitpid(cpid, &status);
    if (wr != cpid || status != 0) fail("sys_waitpid /bin/ucat", status);
    if (strcmp(outbuf, echo_msg) != 0) fail("ucat echo mismatch", -1);
    printf("[proctest] [OK] pipe + spawn(/bin/ucat, PID=%ld) -> \"%s\" + waitpid(0)\n",
        cpid, outbuf);

    /* 5. Fault & Kill FD cleanup checks (child holds pipe write end -> EOF + zero leaks) */
    if (sys_pipe(out_p) != 0) fail("sys_pipe fault_p", -1);
    char *fault_argv[] = {"/bin/fault", NULL};
    int32_t fault_fds[3] = {-1, out_p[1], -1};
    cpid = sys_spawn("/bin/fault", fault_argv, fault_fds);
    if (cpid <= 0) fail("sys_spawn /bin/fault", cpid);
    sys_close(out_p[1]);
    while (sys_read(out_p[0], outbuf, sizeof(outbuf)) > 0) {}
    sys_close(out_p[0]);
    status = 0;
    wr = sys_waitpid(cpid, &status);
    if (wr != cpid || status != -11) fail("fault child status != -11", status);

    if (sys_pipe(out_p) != 0) fail("sys_pipe kill_p", -1);
    char *hello_argv[] = {"/bin/hello", NULL};
    int32_t hello_fds[3] = {-1, out_p[1], -1};
    cpid = sys_spawn("/bin/hello", hello_argv, hello_fds);
    if (cpid <= 0) fail("sys_spawn /bin/hello for kill", cpid);
    sys_close(out_p[1]);
    if (sys_kill((int64_t)mypid, 0) != 0) fail("sys_kill(self, 0)", -1);
    if (sys_kill(999999, 0) != -ESRCH) fail("sys_kill(invalid, 0)", -1);
    if (sys_kill(cpid, 9) != 0) fail("sys_kill(child, 9)", -1);
    while (sys_read(out_p[0], outbuf, sizeof(outbuf)) > 0) {}
    sys_close(out_p[0]);
    status = 0;
    wr = sys_waitpid(cpid, &status);
    if (wr != cpid || status != -9) fail("killed child status != -9", status);
    printf("[proctest] [OK] fault (-11) & sys_kill (-9) FD cleanup checks\n");

    /* 6. sys_dns_resolve + malloc over sys_brk */
    uint8_t ip[4];
    r = sys_dns_resolve("10.0.2.2", ip);
    if (r != 0 || ip[0] != 10 || ip[1] != 0 || ip[2] != 2 || ip[3] != 2) {
        fail("sys_dns_resolve(10.0.2.2)", r);
    }
    char *heap = (char *)malloc(2048);
    if (heap == NULL) fail("malloc(2048)", -1);
    memset(heap, 0x5A, 2048);
    if (heap[0] != 0x5A || heap[2047] != 0x5A) fail("malloc readback", -1);
    printf("[proctest] [OK] dns_resolve(10.0.2.2) + malloc(2048)\n");

    /* 7. Strict -EFAULT user-pointer validation checks (kernel, unmapped, RO .text) */
    int32_t ep[2];
    if (sys_pipe(ep) != 0) fail("sys_pipe efault", -1);
    if (sys_read(ep[0], (void *)0x40100000UL, 8) != -EFAULT) fail("read kernel ptr", -1);
    if (sys_read(ep[0], (void *)_start, 8) != -EFAULT) fail("read RO .text ptr", -1);
    if (sys_read(ep[0], (void *)0x800F0000UL, 8) != -EFAULT) fail("read unmapped ptr", -1);
    sys_close(ep[0]);
    sys_close(ep[1]);

    if (sys_open((const char *)0x40100000UL, O_RDONLY) != -EFAULT) fail("open kernel ptr", -1);
    if (sys_open((const char *)0x800F0000UL, O_RDONLY) != -EFAULT) fail("open unmapped ptr", -1);
    if (sys_stat("/proc/version", (user_stat_t *)0x40100000UL) != -EFAULT) fail("stat kernel buf", -1);
    if (sys_stat("/proc/version", (user_stat_t *)_start) != -EFAULT) fail("stat RO buf", -1);
    if (sys_pipe((int32_t *)0x40100000UL) != -EFAULT) fail("pipe kernel ptr", -1);
    if (sys_pipe((int32_t *)_start) != -EFAULT) fail("pipe RO ptr", -1);
    if (sys_spawn((const char *)0x40100000UL, NULL, NULL) != -EFAULT) fail("spawn kernel path", -1);
    if (sys_http_get("http://10.0.2.2/", (void *)0x40100000UL, 16, NULL) != -EFAULT) fail("http_get kernel buf", -1);
    if (sys_dns_resolve("10.0.2.2", (uint8_t *)_start) != -EFAULT) fail("dns RO buf", -1);
    printf("[proctest] [OK] all -EFAULT bounds checks (kernel/unmapped/RO)\n");

    /* 8. Edge-case validation: empty paths, >64KiB write_all, >32 argv rejection, non-child waitpid */
    if (sys_stat("", &st) != -ENOENT) fail("stat empty path", -1);
    if (sys_mkdir("") != -ENOENT) fail("mkdir empty path", -1);
    if (sys_unlink("") != -ENOENT) fail("unlink empty path", -1);
    if (sys_rename("", "/x") != -ENOENT) fail("rename empty old", -1);
    if (sys_rename("/x", "") != -ENOENT) fail("rename empty new", -1);
    if (sys_waitpid(1, &status) != -ECHILD) fail("waitpid non-child", -1);

    char *too_many[34];
    for (int i = 0; i < 33; i++) too_many[i] = "x";
    too_many[33] = NULL;
    if (sys_spawn("/bin/ucat", too_many, NULL) != -EINVAL) fail("spawn >32 argv", -1);

    int64_t nullfd = sys_open("/dev/null", O_WRONLY);
    if (nullfd < 0) fail("open /dev/null", nullfd);
    char *big = (char *)malloc(70000);
    if (big == NULL) fail("malloc(70000)", -1);
    memset(big, 'Z', 70000);
    if (write_all((int)nullfd, big, 70000) != 70000) fail("write_all >64KiB", -1);
    sys_close((int)nullfd);
    printf("[proctest] [OK] edge cases (empty paths, >64KiB write, >32 argv, non-child waitpid)\n");

    /* 9. EL0 cwd: sys_getcwd / sys_chdir + relative path resolution + child inheritance */
    char cwd[128];
    r = sys_getcwd(cwd, sizeof(cwd));
    if (r != 2 || strcmp(cwd, "/") != 0) fail("initial sys_getcwd != /", r);
    if (sys_getcwd(cwd, 0) != -EINVAL) fail("getcwd size=0", -1);
    if (sys_getcwd(cwd, 1) != -ERANGE) fail("getcwd size=1", -1);
    if (sys_getcwd((char *)0x40100000UL, 32) != -EFAULT) fail("getcwd kernel ptr", -1);
    if (sys_getcwd((char *)_start, 32) != -EFAULT) fail("getcwd RO ptr", -1);
    if (sys_chdir("") != -ENOENT) fail("chdir empty", -1);
    if (sys_chdir("/no_such_dir_xyz") != -ENOENT) fail("chdir missing", -1);
    if (sys_chdir("/README.txt") != -ENOTDIR) fail("chdir file", -1);
    if (sys_chdir((const char *)0x40100000UL) != -EFAULT) fail("chdir kernel ptr", -1);

    const char *cdir = "/tmp_cwd_test";
    sys_unlink("/tmp_cwd_test/rel.txt");
    sys_unlink("/tmp_cwd_test/rel2.txt");
    sys_unlink(cdir);
    if (sys_mkdir(cdir) != 0) fail("mkdir /tmp_cwd_test", -1);
    if (sys_chdir(cdir) != 0) fail("chdir /tmp_cwd_test", -1);
    r = sys_getcwd(cwd, sizeof(cwd));
    if (r <= 0 || strcmp(cwd, cdir) != 0) fail("getcwd after chdir", r);

    int64_t rfd = sys_open("rel.txt", O_CREAT | O_WRONLY | O_TRUNC);
    if (rfd < 0) fail("open relative rel.txt", rfd);
    if (write_all((int)rfd, "cwd-ok", 6) != 6) fail("write relative rel.txt", -1);
    sys_close((int)rfd);

    user_stat_t rst;
    if (sys_stat("rel.txt", &rst) != 0 || rst.size != 6) fail("stat relative rel.txt", -1);
    if (sys_rename("rel.txt", "rel2.txt") != 0) fail("rename relative", -1);

    int64_t rel_dfd = sys_open(".", O_RDONLY);
    if (rel_dfd < 0) fail("open relative .", rel_dfd);
    user_dirent_t rel_dents[4];
    int64_t rdn = sys_getdents((int)rel_dfd, rel_dents, sizeof(rel_dents));
    sys_close((int)rel_dfd);
    if (rdn != (int64_t)sizeof(user_dirent_t) || strcmp(rel_dents[0].name, "rel2.txt") != 0) {
        fail("getdents relative .", rdn);
    }

    /* Child inherits cwd and resolves relative executable path ../bin/ucat & arg rel2.txt */
    char capbuf[512];
    char *rel_ucat_argv[] = {"ucat", "rel2.txt", NULL};
    int64_t child_rc = -1;
    if (run_capture("../bin/ucat", rel_ucat_argv, capbuf, sizeof(capbuf), &child_rc) < 0 ||
        child_rc != 0 || strcmp(capbuf, "cwd-ok") != 0) {
        fail("spawn relative ../bin/ucat with inherited cwd", child_rc);
    }

    if (sys_unlink("rel2.txt") != 0) fail("unlink relative rel2.txt", -1);
    if (sys_chdir("..") != 0) fail("chdir ..", -1);
    r = sys_getcwd(cwd, sizeof(cwd));
    if (r != 2 || strcmp(cwd, "/") != 0) fail("getcwd after chdir ..", r);
    if (sys_unlink(cdir) != 0) fail("unlink /tmp_cwd_test", -1);
    printf("[proctest] [OK] cwd syscalls (getcwd/chdir + relative paths + child inheritance)\n");

    /* 10. POSIX Socket FD error handling & EFAULT checks (+ live TCP check when host/port passed) */
    if (sys_socket(99, SOCK_STREAM, 0) != -EAFNOSUPPORT) fail("socket bad family", -1);
    if (sys_socket(AF_INET, 99, 0) != -EPROTONOSUPPORT) fail("socket bad type", -1);
    if (sys_socket(AF_INET, SOCK_STREAM, IPPROTO_UDP) != -EPROTONOSUPPORT) fail("socket bad proto", -1);

    user_sockaddr_in_t saddr;
    saddr.family = AF_INET;
    saddr.port = htons(80);
    saddr.ip[0] = 10; saddr.ip[1] = 0; saddr.ip[2] = 2; saddr.ip[3] = 2;

    if (sys_connect(0, &saddr, sizeof(saddr)) != -ENOTSOCK) fail("connect non-socket fd 0", -1);
    if (sys_connect(99, &saddr, sizeof(saddr)) != -EBADF) fail("connect bad fd", -1);

    int64_t sfd = sys_socket(AF_INET, SOCK_STREAM, 0);
    if (sfd < 0) fail("sys_socket SOCK_STREAM", sfd);
    char sbuf[16];
    if (sys_read((int)sfd, sbuf, sizeof(sbuf)) != -ENOTCONN) fail("tcp read unconnected", -1);
    if (sys_write((int)sfd, "x", 1) != -ENOTCONN) fail("tcp write unconnected", -1);
    if (sys_sendto((int)sfd, "x", 1, 0, NULL, 0) != -ENOTCONN) fail("tcp sendto unconnected", -1);
    if (sys_recvfrom((int)sfd, sbuf, sizeof(sbuf), 0, NULL, NULL) != -ENOTCONN) fail("tcp recvfrom unconnected", -1);
    if (sys_connect((int)sfd, (const user_sockaddr_in_t *)0x40100000UL, sizeof(saddr)) != -EFAULT) fail("connect kernel ptr", -1);
    if (sys_connect((int)sfd, &saddr, 4) != -EINVAL) fail("connect short addrlen", -1);
    user_sockaddr_in_t bad_addr = saddr;
    bad_addr.family = 99;
    if (sys_connect((int)sfd, &bad_addr, sizeof(bad_addr)) != -EAFNOSUPPORT) fail("connect bad family", -1);
    bad_addr.family = AF_INET;
    bad_addr.port = 0;
    if (sys_connect((int)sfd, &bad_addr, sizeof(bad_addr)) != -EINVAL) fail("connect port 0", -1);
    if (sys_close((int)sfd) != 0) fail("close tcp socket", -1);

    int64_t ufd = sys_socket(AF_INET, SOCK_DGRAM, 0);
    if (ufd < 0) fail("sys_socket SOCK_DGRAM", ufd);
    if (sys_sendto((int)ufd, "hi", 2, 0, NULL, 0) != -EDESTADDRREQ) fail("udp sendto no dest", -1);
    if (sys_sendto((int)ufd, (const void *)0x40100000UL, 4, 0, &saddr, sizeof(saddr)) != -EFAULT) fail("udp sendto kernel buf", -1);
    if (sys_recvfrom((int)ufd, (void *)_start, 4, 0, NULL, NULL) != -EFAULT) fail("udp recvfrom RO buf", -1);
    if (sys_connect((int)ufd, &saddr, sizeof(saddr)) != 0) fail("udp connect peer bind", -1);
    if (sys_recvfrom((int)ufd, sbuf, sizeof(sbuf), 0, NULL, NULL) != -EAGAIN) fail("udp recvfrom empty", -1);
    if (sys_close((int)ufd) != 0) fail("close udp socket", -1);

    /* Optional live TCP socket transfer test when invoked as: proctest <host> <port> */
    if (argc >= 3 && argv != NULL && argv[1] != NULL && argv[2] != NULL) {
        uint8_t tip[4];
        int64_t tport = atoi(argv[2]);
        if (sys_dns_resolve(argv[1], tip) != 0 || tport <= 0 || tport > 65535) {
            fail("live socket target resolve", -1);
        }
        int64_t tfd = sys_socket(AF_INET, SOCK_STREAM, 0);
        if (tfd < 0) fail("live tcp socket", tfd);
        user_sockaddr_in_t taddr;
        taddr.family = AF_INET;
        taddr.port = htons((uint16_t)tport);
        memcpy(taddr.ip, tip, 4);
        r = sys_connect((int)tfd, &taddr, sizeof(taddr));
        if (r != 0) {
            sys_close((int)tfd);
            fail("live tcp connect", r);
        }
        const char *req = "GET / HTTP/1.0\r\nHost: 10.0.2.2\r\n\r\n";
        if (write_all((int)tfd, req, strlen(req)) != (int64_t)strlen(req)) {
            sys_close((int)tfd);
            fail("live tcp write", -1);
        }
        char tbuf[256];
        int64_t tn = sys_read((int)tfd, tbuf, sizeof(tbuf) - 1);
        sys_close((int)tfd);
        if (tn <= 0) fail("live tcp read", tn);
        tbuf[tn] = '\0';
        printf("[proctest] [OK] live TCP socket transfer (%ld bytes from %s:%ld)\n", tn, argv[1], tport);
    } else {
        printf("[proctest] [OK] POSIX socket syscalls (TCP/UDP error handling & -EFAULT checks)\n");
    }

    /* 11. /bin/ush -c self-checks (cd, pwd, pipelines, redirection, quotes, chaining) */
    char *ush1[] = {"/bin/ush", "-c", "cd /etc && pwd && ucat motd", NULL};
    if (run_capture("/bin/ush", ush1, capbuf, sizeof(capbuf), &child_rc) < 0 ||
        child_rc != 0 || strstr(capbuf, "/etc") == NULL || strstr(capbuf, "GoOS") == NULL) {
        fail("ush -c cd/pwd/ucat", child_rc);
    }

    char *ush2[] = {"/bin/ush", "-c", "uls /bin | ugrep ush | uwc -l", NULL};
    if (run_capture("/bin/ush", ush2, capbuf, sizeof(capbuf), &child_rc) < 0 ||
        child_rc != 0 || atoi(capbuf) != 1) {
        fail("ush -c pipeline uls|ugrep|uwc", child_rc);
    }

    sys_unlink("/tmp/pt_ush.txt");
    char *ush3[] = {"/bin/ush", "-c", "echo 'line one' > /tmp/pt_ush.txt && echo \"line two\" >> /tmp/pt_ush.txt && uwc -l < /tmp/pt_ush.txt", NULL};
    if (run_capture("/bin/ush", ush3, capbuf, sizeof(capbuf), &child_rc) < 0 ||
        child_rc != 0 || atoi(capbuf) != 2) {
        sys_unlink("/tmp/pt_ush.txt");
        fail("ush -c redir >/>>/<", child_rc);
    }
    sys_unlink("/tmp/pt_ush.txt");

    char *ush4[] = {"/bin/ush", "-c", "cd /no_such_dir && echo BAD; echo OK_CHAIN", NULL};
    if (run_capture("/bin/ush", ush4, capbuf, sizeof(capbuf), &child_rc) < 0 ||
        child_rc != 0 || strstr(capbuf, "OK_CHAIN") == NULL || strstr(capbuf, "BAD") != NULL) {
        fail("ush -c && short-circuit and ;", child_rc);
    }
    printf("[proctest] [OK] /bin/ush -c self-checks (cd/pwd/pipes/redir/quotes/&&/;)\n");

    printf("[proctest] ALL TESTS PASSED\n");
    sys_exit(0);
}
