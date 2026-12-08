/*
 * mockgen: a mock kernel that writes struct kernel_log records (kernel_log.h)
 * to a drone agent.
 *
 *   mockgen <socket-path>
 *
 * Connects to the agent's Unix domain socket and writes one INFO record every
 * 200 ms until the connection closes or it is signalled. It exits with status
 * 1 when it cannot connect or write; the simulator restarts it.
 */
#define _POSIX_C_SOURCE 200809L

#include <errno.h>
#include <signal.h>
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <time.h>
#include <unistd.h>

#include "kernel_log.h"

#define INTERVAL_NS (200L * 1000 * 1000)

static volatile sig_atomic_t stop;

static void on_signal(int sig) {
    (void)sig;
    stop = 1;
}

static uint64_t now_ns(void) {
    struct timespec ts;
    clock_gettime(CLOCK_REALTIME, &ts);
    return (uint64_t)ts.tv_sec * 1000000000u + (uint64_t)ts.tv_nsec;
}

static int connect_socket(const char *path) {
    struct sockaddr_un addr;
    if (strlen(path) >= sizeof(addr.sun_path)) {
        fprintf(stderr, "mockgen: socket path too long: %s\n", path);
        return -1;
    }
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) {
        perror("mockgen: socket");
        return -1;
    }
    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    strcpy(addr.sun_path, path);
    if (connect(fd, (struct sockaddr *)&addr, sizeof(addr)) < 0) {
        fprintf(stderr, "mockgen: connect %s: %s\n", path, strerror(errno));
        close(fd);
        return -1;
    }
    return fd;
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

int main(int argc, char **argv) {
    if (argc != 2) {
        fprintf(stderr, "usage: mockgen <socket-path>\n");
        return 2;
    }

    struct sigaction sa;
    memset(&sa, 0, sizeof(sa));
    sa.sa_handler = on_signal;
    sigaction(SIGINT, &sa, NULL);
    sigaction(SIGTERM, &sa, NULL);
    signal(SIGPIPE, SIG_IGN); /* a closed socket shows up as a write error */

    int fd = connect_socket(argv[1]);
    if (fd < 0) return 1;

    uint32_t flow_id = 0;
    while (!stop) {
        struct kernel_log rec;
        memset(&rec, 0, sizeof(rec)); /* zero the padding and the unused message bytes */
        rec.timestamp = now_ns();
        rec.log_level = KERNEL_LOG_INFO;
        rec.error_code = 0;
        rec.flow_id = ++flow_id;
        snprintf(rec.message, sizeof(rec.message), "heartbeat %u: all subsystems nominal", flow_id);

        if (write_record(fd, &rec) < 0) {
            if (stop) break;
            fprintf(stderr, "mockgen: write: %s\n", strerror(errno));
            close(fd);
            return 1;
        }

        struct timespec delay = {0, INTERVAL_NS};
        nanosleep(&delay, NULL); /* a signal cuts the sleep short; the loop then exits */
    }
    close(fd);
    return 0;
}
