/*
 * mockgen: a mock kernel that writes struct kernel_log records (kernel_log.h)
 * to a drone agent.
 *
 *   mockgen [--rate <events/s>] [--seed <n>] <socket-path>
 *   mockgen --golden <n> --seed <s> [--rate <events/s>] <file> > expected.json
 *
 * Creates the Unix domain socket at <socket-path> (replacing a stale file)
 * and listens on it, as a kernel exposing its log would. The drone's agent
 * connects to it; while one is connected, the generator writes records to it
 * at --rate events per second on average (default 5), with a realistic level
 * mix and message templates (gen.h). When the agent disconnects, it waits for
 * the next one. --seed fixes the randomness; without it the generator seeds
 * from the clock and its process ID. A stale socket file nobody serves is
 * replaced, but a live socket or another kind of file is not. The socket
 * file is removed on exit, and the generator exits when its parent does.
 *
 * Control channel: single characters on stdin switch the mode (see gen.h):
 * n normal, e error episode, s log storm, q quit. When stdin closes, the
 * generator keeps running in its current mode. The control channel is our own
 * extra; nothing after the agent's decoder may rely on it.
 *
 * Golden mode writes n records to <file> without a socket or the clock, and
 * the values the agent must decode from them as JSON to stdout (gen.h).
 *
 * Exit status: 0 on q, SIGTERM/SIGINT or finished golden files; 1 when it
 * cannot create the socket (the simulator restarts it); 2 on bad usage.
 */
#define _POSIX_C_SOURCE 200809L

#include <errno.h>
#include <poll.h>
#include <signal.h>
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

#include "gen.h"
#include "kernel_log.h"

/* If the writer falls this far behind schedule (a slow reader), it skips
 * ahead instead of catching up in one burst. */
#define MAX_LAG_NS (1000ULL * 1000 * 1000)
/* The longest single wait: bounds how late a signal that arrives just before
 * poll() is noticed (there is no portable ppoll). */
#define MAX_POLL_MS 100

static volatile sig_atomic_t stop;

static void on_signal(int sig) {
    (void)sig;
    stop = 1;
}

static uint64_t clock_ns(clockid_t id) {
    struct timespec ts;
    clock_gettime(id, &ts);
    return (uint64_t)ts.tv_sec * 1000000000u + (uint64_t)ts.tv_nsec;
}

/* The inode of the socket this process created, so it removes its own
 * socket file on exit and never one that has since replaced it. */
static dev_t socket_dev;
static ino_t socket_ino;

/* Makes path free for a new socket. A socket file nobody listens on (left
 * by a generator that was killed) is removed; a live socket or any other kind
 * of file is left alone and reported. Returns 0 if path is free. */
static int clear_stale_socket(const char *path, const struct sockaddr_un *addr) {
    struct stat st;
    if (lstat(path, &st) < 0) return errno == ENOENT ? 0 : -1;
    if (!S_ISSOCK(st.st_mode)) {
        fprintf(stderr, "mockgen: %s exists and is not a socket; not replacing it\n", path);
        return -1;
    }
    int probe = socket(AF_UNIX, SOCK_STREAM, 0);
    if (probe < 0) return -1;
    int live = connect(probe, (const struct sockaddr *)addr, sizeof(*addr)) == 0;
    close(probe);
    if (live) {
        fprintf(stderr, "mockgen: another process is serving %s\n", path);
        return -1;
    }
    if (unlink(path) < 0 && errno != ENOENT) {
        fprintf(stderr, "mockgen: remove stale %s: %s\n", path, strerror(errno));
        return -1;
    }
    return 0;
}

/* Creates the listening socket at path. Returns the descriptor, or -1. */
static int listen_socket(const char *path) {
    struct sockaddr_un addr;
    if (strlen(path) >= sizeof(addr.sun_path)) {
        fprintf(stderr, "mockgen: socket path too long: %s\n", path);
        return -1;
    }
    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    memcpy(addr.sun_path, path, strlen(path) + 1);
    if (clear_stale_socket(path, &addr) < 0) return -1;

    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) {
        perror("mockgen: socket");
        return -1;
    }
    struct stat st;
    if (bind(fd, (struct sockaddr *)&addr, sizeof(addr)) < 0 || listen(fd, 1) < 0 || lstat(path, &st) < 0) {
        fprintf(stderr, "mockgen: listen on %s: %s\n", path, strerror(errno));
        close(fd);
        return -1;
    }
    socket_dev = st.st_dev;
    socket_ino = st.st_ino;
    return fd;
}

/* Removes the socket file if it is still the one this process created. */
static void remove_own_socket(const char *path) {
    struct stat st;
    if (lstat(path, &st) == 0 && st.st_dev == socket_dev && st.st_ino == socket_ino) unlink(path);
}

/* Writes the whole record, retrying short writes. Returns 0, or -1 on error. */
static int write_record(int fd, const struct kernel_log *rec) {
    const char *p = (const char *)rec;
    size_t left = sizeof(*rec);
    while (left > 0) {
        ssize_t n = write(fd, p, left);
        if (n < 0) {
            if (errno == EINTR && !stop) continue;
            return -1;
        }
        p += n;
        left -= (size_t)n;
    }
    return 0;
}

/* Reads pending control characters. Returns -1 once stdin is closed,
 * 1 on q, and 0 otherwise; *changed is set when the mode was switched. */
static int read_control(int fd, struct gen *g, int *changed) {
    char buf[64];
    ssize_t n = read(fd, buf, sizeof(buf));
    if (n < 0) return errno == EINTR || errno == EAGAIN ? 0 : -1;
    if (n == 0) return -1;
    uint64_t now = clock_ns(CLOCK_MONOTONIC);
    for (ssize_t i = 0; i < n; i++) {
        switch (gen_control(g, buf[i], now)) {
        case GEN_CONTROL_QUIT:
            return 1;
        case GEN_CONTROL_OK:
            *changed = 1;
            break;
        case GEN_CONTROL_UNKNOWN:
            fprintf(stderr, "mockgen: unknown control command 0x%02x\n", (unsigned char)buf[i]);
            break;
        case GEN_CONTROL_IGNORED:
            break;
        }
    }
    return 0;
}

/* --golden: records to opt->path, the expected decoded JSON to stdout. */
static int write_golden(const struct gen_options *opt) {
    FILE *bin = fopen(opt->path, "wb");
    if (bin == NULL) {
        fprintf(stderr, "mockgen: %s: %s\n", opt->path, strerror(errno));
        return 1;
    }
    int rc = gen_write_golden(opt->golden, opt->seed, opt->rate, bin, stdout);
    if (fclose(bin) != 0) rc = -1;
    if (rc != 0) {
        fprintf(stderr, "mockgen: writing golden records failed\n");
        return 1;
    }
    return 0;
}

int main(int argc, char **argv) {
    struct gen_options opt;
    char err[160];
    if (gen_parse_args(argc, argv, &opt, err, sizeof(err)) != 0) {
        fprintf(stderr, "mockgen: %s\n" GEN_USAGE, err);
        return 2;
    }
    if (opt.golden > 0) return write_golden(&opt);
    if (!opt.seed_set) opt.seed = clock_ns(CLOCK_REALTIME) ^ ((uint64_t)getpid() << 32);

    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = on_signal; /* no SA_RESTART: a signal interrupts poll */
    sigaction(SIGINT, &sa, NULL);
    sigaction(SIGTERM, &sa, NULL);
    signal(SIGPIPE, SIG_IGN); /* a closed socket shows up as a write error */

    int listen_fd = listen_socket(opt.path);
    if (listen_fd < 0) return 1;
    /* Exit with the process that started us: an orphaned generator would
     * otherwise hold its socket forever (stdin may be closed or absent).
     * A parent that is PID 1 (a container's main process, or already gone)
     * cannot be told apart from an adoptive one, so then there is no check. */
    pid_t parent = getppid();
    int watch_parent = parent != 1;

    struct gen g;
    gen_init(&g, opt.seed, opt.rate);
    int control_fd = STDIN_FILENO; /* -1 once closed: poll then ignores it */
    int client = -1;               /* the connected agent, if any */
    uint64_t next_at = 0;
    int status = 0;

    while (!stop && (!watch_parent || getppid() == parent)) {
        /* Check the control channel (and, with no agent connected, the
         * listening socket) on every pass, without waiting when a record is
         * due, so commands work even when the writer is behind. */
        uint64_t now = clock_ns(CLOCK_MONOTONIC);
        int timeout_ms = MAX_POLL_MS;
        if (client >= 0) {
            uint64_t wait_ms = now < next_at ? (next_at - now + 999999) / 1000000 : 0;
            timeout_ms = wait_ms > MAX_POLL_MS ? MAX_POLL_MS : (int)wait_ms;
        }
        struct pollfd p[2] = {
            {.fd = control_fd, .events = POLLIN, .revents = 0},
            {.fd = client < 0 ? listen_fd : -1, .events = POLLIN, .revents = 0},
        };
        int ready = poll(p, 2, timeout_ms);
        if (ready < 0 && errno != EINTR) {
            perror("mockgen: poll");
            status = 1;
            break;
        }
        if (ready > 0 && (p[0].revents & POLLIN)) {
            int changed = 0;
            int r = read_control(control_fd, &g, &changed);
            if (r > 0) break; /* q */
            if (r < 0) control_fd = -1;
            /* A new mode takes effect now, not after the old interval. */
            if (changed) next_at = clock_ns(CLOCK_MONOTONIC);
        } else if (ready > 0 && (p[0].revents & (POLLHUP | POLLERR | POLLNVAL))) {
            control_fd = -1;
        }
        if (ready > 0 && (p[1].revents & POLLIN)) {
            client = accept(listen_fd, NULL, NULL);
            if (client >= 0) {
                next_at = clock_ns(CLOCK_MONOTONIC);
            } else if (errno != EINTR) {
                /* Out of descriptors, say: the connection stays queued, so
                 * pause instead of spinning on it. */
                perror("mockgen: accept");
                struct timespec pause = {0, MAX_POLL_MS * 1000000L};
                nanosleep(&pause, NULL);
            }
        }

        now = clock_ns(CLOCK_MONOTONIC);
        if (stop || client < 0 || now < next_at) continue;
        struct kernel_log rec;
        gen_next(&g, now, clock_ns(CLOCK_REALTIME), &rec);
        if (write_record(client, &rec) < 0) {
            if (stop) break;
            /* The agent went away: wait for it to connect again. */
            close(client);
            client = -1;
            continue;
        }
        next_at += gen_interval_ns(&g, now);
        if (now > next_at + MAX_LAG_NS) next_at = now;
    }
    if (client >= 0) close(client);
    close(listen_fd);
    remove_own_socket(opt.path);
    return status;
}
