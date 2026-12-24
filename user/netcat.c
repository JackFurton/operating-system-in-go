/*
 * /bin/netcat — GoOS EL0 POSIX Socket Client
 *
 * Usage:
 *   /bin/netcat [-u] <host> <port> [request_string]
 *
 * Resolves <host> via sys_dns_resolve, opens a TCP (SOCK_STREAM) or UDP
 * (-u, SOCK_DGRAM) socket via sys_socket + sys_connect, sends [request_string]
 * (unescaping \r, \n, \t, \\) or stdin until EOF, streams the peer response
 * to stdout, and closes the socket cleanly.
 */
#include "lib.h"

static char g_req_buf[4096];
static char g_rx_buf[2048];

static uint64_t unescape_request(const char *src, char *dst, uint64_t cap) {
    uint64_t out = 0;
    for (uint64_t i = 0; src[i] != '\0' && out < cap; i++) {
        if (src[i] == '\\' && src[i + 1] != '\0') {
            char nx = src[i + 1];
            if (nx == 'r') {
                dst[out++] = '\r';
                i++;
                continue;
            }
            if (nx == 'n') {
                dst[out++] = '\n';
                i++;
                continue;
            }
            if (nx == 't') {
                dst[out++] = '\t';
                i++;
                continue;
            }
            if (nx == '\\') {
                dst[out++] = '\\';
                i++;
                continue;
            }
        }
        dst[out++] = src[i];
    }
    return out;
}

static uint64_t read_stdin_all(char *dst, uint64_t cap) {
    uint64_t total = 0;
    while (total < cap) {
        int64_t n = sys_read(0, dst + total, cap - total);
        if (n <= 0) {
            break;
        }
        total += (uint64_t)n;
    }
    return total;
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    int is_udp = 0;
    uint64_t idx = 1;

    if (idx < argc && strcmp(argv[idx], "-u") == 0) {
        is_udp = 1;
        idx++;
    }

    if (argc - idx < 2) {
        dprintf(2, "usage: netcat [-u] <host> <port> [request_string]\n");
        sys_exit(1);
    }

    const char *host = argv[idx];
    int64_t port = atoi(argv[idx + 1]);
    if (port <= 0 || port > 65535) {
        dprintf(2, "netcat: invalid port: %s\n", argv[idx + 1]);
        sys_exit(1);
    }

    uint8_t ip[4];
    int64_t rc = sys_dns_resolve(host, ip);
    if (rc < 0) {
        dprintf(2, "netcat: dns lookup failed for %s (%ld)\n", host, rc);
        sys_exit(1);
    }

    int sock_type = is_udp ? SOCK_DGRAM : SOCK_STREAM;
    int64_t sfd = sys_socket(AF_INET, sock_type, 0);
    if (sfd < 0) {
        dprintf(2, "netcat: socket failed (%ld)\n", sfd);
        sys_exit(1);
    }

    user_sockaddr_in_t addr;
    addr.family = AF_INET;
    addr.port = htons((uint16_t)port);
    addr.ip[0] = ip[0];
    addr.ip[1] = ip[1];
    addr.ip[2] = ip[2];
    addr.ip[3] = ip[3];

    rc = sys_connect((int)sfd, &addr, sizeof(addr));
    if (rc < 0) {
        dprintf(2, "netcat: connect %u.%u.%u.%u:%ld failed (%ld)\n",
            (unsigned)ip[0], (unsigned)ip[1], (unsigned)ip[2], (unsigned)ip[3], port, rc);
        sys_close((int)sfd);
        sys_exit(1);
    }

    uint64_t req_len = 0;
    if (argc - idx >= 3) {
        req_len = unescape_request(argv[idx + 2], g_req_buf, sizeof(g_req_buf));
    } else {
        req_len = read_stdin_all(g_req_buf, sizeof(g_req_buf));
    }

    if (is_udp) {
        int64_t sent = sys_sendto((int)sfd, g_req_buf, req_len, 0, &addr, sizeof(addr));
        if (sent < 0) {
            dprintf(2, "netcat: sendto failed (%ld)\n", sent);
            sys_close((int)sfd);
            sys_exit(1);
        }
        user_sockaddr_in_t from;
        uint32_t fromlen = sizeof(from);
        int64_t n = sys_recvfrom((int)sfd, g_rx_buf, sizeof(g_rx_buf), 0, &from, &fromlen);
        if (n < 0) {
            dprintf(2, "netcat: recvfrom failed (%ld)\n", n);
            sys_close((int)sfd);
            sys_exit(1);
        }
        if (n > 0) {
            write_all(1, g_rx_buf, (uint64_t)n);
        }
        sys_close((int)sfd);
        sys_exit(0);
    }

    if (req_len > 0) {
        int64_t w = write_all((int)sfd, g_req_buf, req_len);
        if (w < 0) {
            dprintf(2, "netcat: write failed (%ld)\n", w);
            sys_close((int)sfd);
            sys_exit(1);
        }
    }

    for (;;) {
        int64_t n = sys_read((int)sfd, g_rx_buf, sizeof(g_rx_buf));
        if (n < 0) {
            dprintf(2, "netcat: read failed (%ld)\n", n);
            sys_close((int)sfd);
            sys_exit(1);
        }
        if (n == 0) {
            break;
        }
        if (write_all(1, g_rx_buf, (uint64_t)n) < 0) {
            sys_close((int)sfd);
            sys_exit(1);
        }
    }

    sys_close((int)sfd);
    sys_exit(0);
}
