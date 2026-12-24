/*
 * /bin/ush — GoOS Interactive EL0 Userspace Shell
 *
 * Pure unprivileged AArch64 EL0 shell supporting:
 *   - Interactive REPL ("ush:/path> " with Backspace, Ctrl-C, Ctrl-D exit)
 *   - Non-interactive mode: ush -c "<cmdline>"
 *   - Single & double quotes ('...', "...") and backslash escapes
 *   - Basic variable expansion ($?, $PWD, $PATH, $HOME, $SHELL)
 *   - Command chaining (; and &&)
 *   - Multi-stage pipelines (|) via sys_pipe + sys_dup2 + sys_spawn + sys_waitpid
 *   - Redirection (<, >, >>)
 *   - Built-ins: cd, pwd, exit, help, echo
 *   - $PATH=/bin resolution for EL0 utilities
 */
#include "lib.h"

#define MAX_LINE     512
#define MAX_TOKENS   64
#define MAX_WORD_BUF 2048
#define MAX_STAGES   8
#define MAX_ARGS     31
#define MAX_PATH     256

typedef enum {
    TOK_WORD = 0,
    TOK_PIPE,
    TOK_SEMI,
    TOK_AND,
    TOK_REDIR_IN,
    TOK_REDIR_OUT,
    TOK_REDIR_APPEND
} tok_kind_t;

typedef struct {
    tok_kind_t kind;
    char      *text;
} token_t;

typedef struct {
    char *argv[MAX_ARGS + 1];
    int   argc;
    char *in_file;
    char *out_file;
    int   append_out;
} stage_t;

/* Static .bss storage to keep EL0 16 KiB stack usage minimal. */
static char     g_rx_buf[512];
static int      g_rx_pos = 0;
static int      g_rx_len = 0;

static char     g_line[MAX_LINE];
static char     g_cwd[MAX_PATH];
static char     g_word_pool[MAX_WORD_BUF];
static token_t  g_tokens[MAX_TOKENS];
static stage_t  g_stages[MAX_STAGES];
static char     g_exe_path[MAX_PATH];

static int      g_last_status = 0;
static int      g_exit_requested = 0;
static int      g_exit_code = 0;

static void get_cwd_safe(char *dst, uint64_t cap) {
    int64_t r = sys_getcwd(dst, cap);
    if (r <= 0) {
        dst[0] = '/';
        dst[1] = '\0';
    }
}

static int append_str(char *pool, int *pos, int max_pos, const char *s) {
    while (*s != '\0') {
        if (*pos >= max_pos - 1) {
            return -1;
        }
        pool[(*pos)++] = *s++;
    }
    return 0;
}

static int expand_var(const char *line, int idx, char *pool, int *wpos, int max_pos) {
    char name[32];
    int nlen = 0;
    int next = idx + 1;

    if (line[next] == '?') {
        char num[24];
        itoa((int64_t)g_last_status, num, 10);
        append_str(pool, wpos, max_pos, num);
        return next + 1;
    }

    int braced = 0;
    if (line[next] == '{') {
        braced = 1;
        next++;
    }

    int start = next;
    while (line[next] != '\0') {
        char c = line[next];
        if (braced && c == '}') {
            break;
        }
        int ok = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
                 (c >= '0' && c <= '9') || c == '_' || (braced && c == '?' && nlen == 0);
        if (!ok) {
            break;
        }
        if (nlen < (int)sizeof(name) - 1) {
            name[nlen++] = c;
        }
        next++;
    }
    name[nlen] = '\0';

    if (braced) {
        if (line[next] != '}') {
            if (*wpos < max_pos - 1) pool[(*wpos)++] = '$';
            return idx + 1;
        }
        next++;
    }

    if (nlen == 0) {
        if (*wpos < max_pos - 1) pool[(*wpos)++] = '$';
        return start;
    }

    if (strcmp(name, "?") == 0) {
        char num[24];
        itoa((int64_t)g_last_status, num, 10);
        append_str(pool, wpos, max_pos, num);
    } else if (strcmp(name, "PATH") == 0) {
        append_str(pool, wpos, max_pos, "/bin");
    } else if (strcmp(name, "PWD") == 0) {
        char tmp[MAX_PATH];
        get_cwd_safe(tmp, sizeof(tmp));
        append_str(pool, wpos, max_pos, tmp);
    } else if (strcmp(name, "HOME") == 0) {
        append_str(pool, wpos, max_pos, "/");
    } else if (strcmp(name, "SHELL") == 0) {
        append_str(pool, wpos, max_pos, "/bin/ush");
    }
    return next;
}

/* Returns number of tokens (>= 0), or -1 on syntax error. */
static int tokenize(const char *line) {
    int ntok = 0;
    int wpos = 0;
    int i = 0;

    while (line[i] != '\0') {
        while (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
            i++;
        }
        if (line[i] == '\0' || line[i] == '#') {
            break;
        }
        if (ntok >= MAX_TOKENS) {
            dprintf(2, "ush: too many tokens\n");
            return -1;
        }

        /* Operators */
        if (line[i] == '|') {
            g_tokens[ntok].kind = TOK_PIPE;
            g_tokens[ntok].text = "|";
            ntok++;
            i++;
            continue;
        }
        if (line[i] == ';') {
            g_tokens[ntok].kind = TOK_SEMI;
            g_tokens[ntok].text = ";";
            ntok++;
            i++;
            continue;
        }
        if (line[i] == '&' && line[i + 1] == '&') {
            g_tokens[ntok].kind = TOK_AND;
            g_tokens[ntok].text = "&&";
            ntok++;
            i += 2;
            continue;
        }
        if (line[i] == '<') {
            g_tokens[ntok].kind = TOK_REDIR_IN;
            g_tokens[ntok].text = "<";
            ntok++;
            i++;
            continue;
        }
        if (line[i] == '>') {
            if (line[i + 1] == '>') {
                g_tokens[ntok].kind = TOK_REDIR_APPEND;
                g_tokens[ntok].text = ">>";
                ntok++;
                i += 2;
            } else {
                g_tokens[ntok].kind = TOK_REDIR_OUT;
                g_tokens[ntok].text = ">";
                ntok++;
                i++;
            }
            continue;
        }

        /* Word token (supports mixed unquoted, 'single', "double" segments) */
        if (wpos >= MAX_WORD_BUF - 1) {
            dprintf(2, "ush: command line too long\n");
            return -1;
        }
        char *word_start = &g_word_pool[wpos];
        while (line[i] != '\0') {
            char c = line[i];
            if (c == ' ' || c == '\t' || c == '\r' || c == '\n' ||
                c == '|' || c == ';' || c == '<' || c == '>' ||
                (c == '&' && line[i + 1] == '&')) {
                break;
            }
            if (c == '\'') {
                i++;
                while (line[i] != '\0' && line[i] != '\'') {
                    if (wpos >= MAX_WORD_BUF - 2) {
                        dprintf(2, "ush: command line too long\n");
                        return -1;
                    }
                    g_word_pool[wpos++] = line[i++];
                }
                if (line[i] != '\'') {
                    dprintf(2, "ush: unterminated single quote\n");
                    return -1;
                }
                i++;
                continue;
            }
            if (c == '"') {
                i++;
                while (line[i] != '\0' && line[i] != '"') {
                    if (line[i] == '\\' && line[i + 1] != '\0') {
                        char nx = line[i + 1];
                        if (nx == '"' || nx == '\\' || nx == '$') {
                            if (wpos >= MAX_WORD_BUF - 2) {
                                dprintf(2, "ush: command line too long\n");
                                return -1;
                            }
                            g_word_pool[wpos++] = nx;
                            i += 2;
                            continue;
                        }
                    }
                    if (line[i] == '$') {
                        i = expand_var(line, i, g_word_pool, &wpos, MAX_WORD_BUF - 1);
                        continue;
                    }
                    if (wpos >= MAX_WORD_BUF - 2) {
                        dprintf(2, "ush: command line too long\n");
                        return -1;
                    }
                    g_word_pool[wpos++] = line[i++];
                }
                if (line[i] != '"') {
                    dprintf(2, "ush: unterminated double quote\n");
                    return -1;
                }
                i++;
                continue;
            }
            if (c == '\\' && line[i + 1] != '\0') {
                i++;
                if (wpos >= MAX_WORD_BUF - 2) {
                    dprintf(2, "ush: command line too long\n");
                    return -1;
                }
                g_word_pool[wpos++] = line[i++];
                continue;
            }
            if (c == '$') {
                i = expand_var(line, i, g_word_pool, &wpos, MAX_WORD_BUF - 1);
                continue;
            }
            if (wpos >= MAX_WORD_BUF - 2) {
                dprintf(2, "ush: command line too long\n");
                return -1;
            }
            g_word_pool[wpos++] = line[i++];
        }
        if (wpos >= MAX_WORD_BUF) {
            dprintf(2, "ush: command line too long\n");
            return -1;
        }
        g_word_pool[wpos++] = '\0';
        g_tokens[ntok].kind = TOK_WORD;
        g_tokens[ntok].text = word_start;
        ntok++;
    }
    return ntok;
}

static int is_builtin(const char *cmd) {
    return strcmp(cmd, "cd") == 0 ||
           strcmp(cmd, "pwd") == 0 ||
           strcmp(cmd, "exit") == 0 ||
           strcmp(cmd, "help") == 0 ||
           strcmp(cmd, "echo") == 0;
}

static int run_builtin(const stage_t *st, int out_fd, int in_pipeline) {
    const char *cmd = st->argv[0];

    if (strcmp(cmd, "cd") == 0) {
        const char *target = (st->argc > 1) ? st->argv[1] : "/";
        if (in_pipeline) {
            return 0;
        }
        int64_t rc = sys_chdir(target);
        if (rc < 0) {
            dprintf(2, "ush: cd: %s: failed (%ld)\n", target, rc);
            return 1;
        }
        return 0;
    }

    if (strcmp(cmd, "pwd") == 0) {
        char buf[MAX_PATH];
        get_cwd_safe(buf, sizeof(buf));
        dprintf(out_fd, "%s\n", buf);
        return 0;
    }

    if (strcmp(cmd, "exit") == 0) {
        int code = (st->argc > 1) ? (int)atoi(st->argv[1]) : g_last_status;
        if (!in_pipeline) {
            g_exit_requested = 1;
            g_exit_code = code;
        }
        return code;
    }

    if (strcmp(cmd, "help") == 0) {
        dprintf(out_fd,
            "GoOS EL0 Userspace Shell (/bin/ush)\n"
            "  Built-ins: cd [dir], pwd, echo [-n] [args...], help, exit [code]\n"
            "  Syntax:    pipes (|), redirect (<, >, >>), chains (;, &&), quotes ('', \"\"), $PWD/$PATH/$?\n"
            "  $PATH:     /bin (uls, ucat, uwc, ugrep, sysinfo, httpget, netcat, hello, fib, proctest)\n");
        return 0;
    }

    if (strcmp(cmd, "echo") == 0) {
        int idx = 1;
        int newline = 1;
        if (idx < st->argc && strcmp(st->argv[idx], "-n") == 0) {
            newline = 0;
            idx++;
        }
        for (int i = idx; i < st->argc; i++) {
            if (i > idx) {
                write_all(out_fd, " ", 1);
            }
            write_all(out_fd, st->argv[i], strlen(st->argv[i]));
        }
        if (newline) {
            write_all(out_fd, "\n", 1);
        }
        return 0;
    }

    return 127;
}

static int resolve_executable(const char *cmd, char *out, uint64_t cap) {
    user_stat_t st;
    if (strchr(cmd, '/') != NULL) {
        uint64_t n = strlen(cmd);
        if (n + 1 > cap) {
            return -1;
        }
        memcpy(out, cmd, n + 1);
        if (sys_stat(out, &st) == 0 && !st.is_dir) {
            return 0;
        }
        return -1;
    }

    const char *prefix = "/bin/";
    uint64_t plen = 5;
    uint64_t clen = strlen(cmd);
    if (plen + clen + 1 > cap) {
        return -1;
    }
    memcpy(out, prefix, plen);
    memcpy(out + plen, cmd, clen + 1);
    if (sys_stat(out, &st) == 0 && !st.is_dir) {
        return 0;
    }
    return -1;
}

static int parse_pipeline(int tok_start, int tok_end, int *out_nstages) {
    int ns = 0;
    memset(g_stages, 0, sizeof(g_stages));

    int i = tok_start;
    while (i < tok_end) {
        if (ns >= MAX_STAGES) {
            dprintf(2, "ush: pipeline too long (max %d)\n", MAX_STAGES);
            return -1;
        }
        stage_t *st = &g_stages[ns];
        while (i < tok_end && g_tokens[i].kind != TOK_PIPE) {
            tok_kind_t k = g_tokens[i].kind;
            if (k == TOK_REDIR_IN) {
                if (i + 1 >= tok_end || g_tokens[i + 1].kind != TOK_WORD) {
                    dprintf(2, "ush: syntax error near '<'\n");
                    return -1;
                }
                st->in_file = g_tokens[i + 1].text;
                i += 2;
            } else if (k == TOK_REDIR_OUT || k == TOK_REDIR_APPEND) {
                if (i + 1 >= tok_end || g_tokens[i + 1].kind != TOK_WORD) {
                    dprintf(2, "ush: syntax error near '>'\n");
                    return -1;
                }
                st->out_file = g_tokens[i + 1].text;
                st->append_out = (k == TOK_REDIR_APPEND);
                i += 2;
            } else if (k == TOK_WORD) {
                if (st->argc < MAX_ARGS) {
                    st->argv[st->argc++] = g_tokens[i].text;
                }
                i++;
            } else {
                dprintf(2, "ush: unexpected token\n");
                return -1;
            }
        }
        st->argv[st->argc] = NULL;
        if (st->argc == 0) {
            dprintf(2, "ush: syntax error: empty command in pipeline\n");
            return -1;
        }
        ns++;
        if (i < tok_end && g_tokens[i].kind == TOK_PIPE) {
            i++;
            if (i >= tok_end) {
                dprintf(2, "ush: syntax error: trailing '|'\n");
                return -1;
            }
        }
    }

    *out_nstages = ns;
    return 0;
}

/*
 * Executes a single pipeline (1..MAX_STAGES stages).
 * Uses sys_pipe + sys_dup2 + sys_spawn + sys_waitpid and guarantees that every
 * opened pipe/redirection FD is closed and every spawned child is reaped so
 * ZERO PMM pages or process slots are leaked.
 */
static int exec_pipeline(int tok_start, int tok_end) {
    int nstages = 0;
    if (parse_pipeline(tok_start, tok_end, &nstages) != 0) {
        return 2;
    }
    if (nstages == 0) {
        return 0;
    }

    /* Fast path: single built-in command with optional redirection via sys_dup2. */
    if (nstages == 1 && is_builtin(g_stages[0].argv[0])) {
        stage_t *st = &g_stages[0];
        int in_fd = -1;
        int out_fd = -1;
        if (st->in_file != NULL) {
            in_fd = (int)sys_open(st->in_file, O_RDONLY);
            if (in_fd < 0) {
                dprintf(2, "ush: %s: open failed (%d)\n", st->in_file, in_fd);
                return 1;
            }
            sys_close(in_fd);
        }
        if (st->out_file != NULL) {
            int flags = O_CREAT | O_WRONLY | (st->append_out ? O_APPEND : O_TRUNC);
            out_fd = (int)sys_open(st->out_file, flags);
            if (out_fd < 0) {
                dprintf(2, "ush: %s: open failed (%d)\n", st->out_file, out_fd);
                return 1;
            }
        }
        int saved_stdout = -1;
        if (out_fd >= 0) {
            /* Redirect fd 1 temporarily using sys_dup2 so built-in output flows cleanly. */
            int64_t dup_save = sys_dup2(1, 15);
            if (dup_save == 15) {
                saved_stdout = 15;
                sys_dup2(out_fd, 1);
            }
        }
        int rc = run_builtin(st, (saved_stdout >= 0) ? 1 : (out_fd >= 0 ? out_fd : 1), 0);
        if (saved_stdout >= 0) {
            sys_dup2(saved_stdout, 1);
            sys_close(saved_stdout);
        }
        if (out_fd >= 0) {
            sys_close(out_fd);
        }
        return rc;
    }

    int64_t pids[MAX_STAGES];
    for (int i = 0; i < MAX_STAGES; i++) {
        pids[i] = -1;
    }

    int prev_read = -1;
    int last_rc = 0;
    int aborted = 0;

    for (int i = 0; i < nstages; i++) {
        stage_t *st = &g_stages[i];
        int32_t next_pipe[2] = {-1, -1};
        if (i < nstages - 1) {
            if (sys_pipe(next_pipe) < 0) {
                dprintf(2, "ush: pipe failed\n");
                last_rc = 1;
                aborted = 1;
                break;
            }
        }

        int redir_in = -1;
        int redir_out = -1;
        int stage_in = prev_read;
        int stage_out = (i < nstages - 1) ? next_pipe[1] : -1;

        if (st->in_file != NULL) {
            redir_in = (int)sys_open(st->in_file, O_RDONLY);
            if (redir_in < 0) {
                dprintf(2, "ush: %s: open failed (%d)\n", st->in_file, redir_in);
                if (next_pipe[0] >= 0) sys_close(next_pipe[0]);
                if (next_pipe[1] >= 0) sys_close(next_pipe[1]);
                last_rc = 1;
                aborted = 1;
                break;
            }
            stage_in = redir_in;
        }
        if (st->out_file != NULL) {
            int flags = O_CREAT | O_WRONLY | (st->append_out ? O_APPEND : O_TRUNC);
            redir_out = (int)sys_open(st->out_file, flags);
            if (redir_out < 0) {
                dprintf(2, "ush: %s: open failed (%d)\n", st->out_file, redir_out);
                if (redir_in >= 0) sys_close(redir_in);
                if (next_pipe[0] >= 0) sys_close(next_pipe[0]);
                if (next_pipe[1] >= 0) sys_close(next_pipe[1]);
                last_rc = 1;
                aborted = 1;
                break;
            }
            stage_out = redir_out;
        }

        if (is_builtin(st->argv[0])) {
            int out_fd = (stage_out >= 0) ? stage_out : 1;
            last_rc = run_builtin(st, out_fd, 1);
            pids[i] = -1;
        } else if (resolve_executable(st->argv[0], g_exe_path, sizeof(g_exe_path)) != 0) {
            dprintf(2, "ush: %s: command not found\n", st->argv[0]);
            last_rc = 127;
            pids[i] = -1;
        } else {
            int32_t child_fds[3] = {(int32_t)stage_in, (int32_t)stage_out, -1};
            int64_t pid = sys_spawn(g_exe_path, st->argv, child_fds);
            if (pid < 0) {
                dprintf(2, "ush: spawn %s failed (%ld)\n", g_exe_path, pid);
                last_rc = 126;
                pids[i] = -1;
            } else {
                pids[i] = pid;
            }
        }

        /* Close parent copies of all stage-specific FDs immediately so EOF propagates. */
        if (redir_in >= 0) sys_close(redir_in);
        if (redir_out >= 0) sys_close(redir_out);
        if (prev_read >= 0) sys_close(prev_read);
        if (next_pipe[1] >= 0) sys_close(next_pipe[1]);
        prev_read = next_pipe[0];
    }

    if (prev_read >= 0) {
        sys_close(prev_read);
    }

    /* Always reap every spawned child to reclaim all kernel slots and PMM pages. */
    for (int i = 0; i < nstages; i++) {
        if (pids[i] > 0) {
            int64_t status = 0;
            sys_waitpid(pids[i], &status);
            if (!aborted && i == nstages - 1) {
                last_rc = (int)status;
            }
        }
    }
    return last_rc;
}

static int exec_line(const char *line) {
    int ntok = tokenize(line);
    if (ntok < 0) {
        g_last_status = 2;
        return 2;
    }
    if (ntok == 0) {
        return g_last_status;
    }

    int pos = 0;
    tok_kind_t prev_op = TOK_SEMI;

    while (pos < ntok) {
        int seg_start = pos;
        while (pos < ntok && g_tokens[pos].kind != TOK_SEMI && g_tokens[pos].kind != TOK_AND) {
            pos++;
        }
        int seg_end = pos;
        tok_kind_t next_op = (pos < ntok) ? g_tokens[pos].kind : TOK_SEMI;
        if (pos < ntok) {
            pos++;
        }

        if (seg_end == seg_start) {
            if (next_op == TOK_AND) {
                dprintf(2, "ush: syntax error near '&&'\n");
                g_last_status = 2;
                return 2;
            }
            prev_op = next_op;
            continue;
        }

        if (prev_op == TOK_AND && g_last_status != 0) {
            /* Short-circuit on failed previous command. */
            prev_op = next_op;
            continue;
        }

        g_last_status = exec_pipeline(seg_start, seg_end);
        if (g_exit_requested) {
            return g_exit_code;
        }
        prev_op = next_op;
    }
    return g_last_status;
}

/*
 * Reads one line from stdin (fd 0).
 * Returns: >=0 line length, -1 on EOF (Ctrl-D), -2 on EINTR (Ctrl-C).
 */
static int read_input_line(char *out, int max_len) {
    int n = 0;
    for (;;) {
        while (g_rx_pos < g_rx_len) {
            char c = g_rx_buf[g_rx_pos++];
            if (c == '\r') {
                continue;
            }
            if (c == '\n') {
                out[n] = '\0';
                return n;
            }
            if (c == 0x03) {
                out[0] = '\0';
                return -2;
            }
            if (c == '\b' || c == 0x7f) {
                if (n > 0) n--;
                continue;
            }
            if (n < max_len - 1) {
                out[n++] = c;
            }
        }

        int64_t r = sys_read(0, g_rx_buf, sizeof(g_rx_buf));
        if (r == -EINTR) {
            g_rx_pos = 0;
            g_rx_len = 0;
            out[0] = '\0';
            return -2;
        }
        if (r < 0) {
            return -1;
        }
        if (r == 0) {
            if (n > 0) {
                out[n] = '\0';
                return n;
            }
            return -1;
        }
        g_rx_pos = 0;
        g_rx_len = (int)r;
    }
}

__attribute__((section(".text.start")))
void _start(uint64_t argc, char **argv) {
    if (argc >= 2 && argv != NULL && argv[1] != NULL) {
        if (strcmp(argv[1], "-c") == 0) {
            if (argc < 3 || argv[2] == NULL) {
                dprintf(2, "usage: ush [-c \"command line\"]\n");
                sys_exit(2);
            }
            int rc = exec_line(argv[2]);
            sys_exit(rc);
        }
        if (strcmp(argv[1], "-h") == 0 || strcmp(argv[1], "--help") == 0) {
            printf("usage: ush [-c \"command line\"]\n");
            sys_exit(0);
        }
    }

    for (;;) {
        get_cwd_safe(g_cwd, sizeof(g_cwd));
        printf("ush:%s> ", g_cwd);

        int r = read_input_line(g_line, sizeof(g_line));
        if (r == -2) {
            /* Ctrl-C interrupted line editing; reprint fresh prompt. */
            continue;
        }
        if (r == -1) {
            /* Ctrl-D / EOF */
            printf("\n");
            break;
        }
        if (r == 0) {
            continue;
        }
        exec_line(g_line);
        if (g_exit_requested) {
            sys_exit(g_exit_code);
        }
    }
    sys_exit(g_last_status);
}
