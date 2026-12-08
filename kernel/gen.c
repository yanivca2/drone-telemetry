/* The mock kernel's event generator; see gen.h. */
#define _POSIX_C_SOURCE 200809L

#include "gen.h"

#include <errno.h>
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

void gen_rng_seed(struct gen_rng *r, uint64_t seed) { r->state = seed; }

uint64_t gen_rng_next(struct gen_rng *r) {
    uint64_t z = (r->state += 0x9e3779b97f4a7c15ULL);
    z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9ULL;
    z = (z ^ (z >> 27)) * 0x94d049bb133111ebULL;
    return z ^ (z >> 31);
}

uint32_t gen_rng_below(struct gen_rng *r, uint32_t n) {
    /* Lemire's multiply-shift: no division, and the bias is negligible here. */
    return (uint32_t)(((gen_rng_next(r) >> 32) * (uint64_t)n) >> 32);
}

/* Linux errno values (not the host's errno.h, which differs on macOS). The
 * record carries them positive, as in the design's example payload. */
enum {
    LINUX_EIO = 5,
    LINUX_EAGAIN = 11,
    LINUX_ENOMEM = 12,
    LINUX_EBUSY = 16,
    LINUX_ENODEV = 19,
    LINUX_ERANGE = 34,
    LINUX_ENODATA = 61,
    LINUX_EPROTO = 71,
    LINUX_ETIMEDOUT = 110,
};

static const struct gen_template debug_templates[] = {
    {"imu: sample batch %u read, %u samples", 99999, 512, 0},
    {"sched: task %u woke after %u us", 4095, 100000, 0},
    {"gps: fix update %u, %u satellites in view", 99999, 32, 0},
    {"mmc0: block %u cached, %u bytes", 999999, 65536, 0},
    {"esc%u: throttle command %u acknowledged", 7, 2000, 0},
};

static const struct gen_template info_templates[] = {
    {"motor%u: spin-up complete at %u rpm", 7, 12000, 0},
    {"battery: cell balance ok, pack %u mV, cycle %u", 26000, 2000, 0},
    {"radio: link up on channel %u, rssi -%u dBm", 165, 120, 0},
    {"nav: waypoint %u reached in %u ms", 999, 600000, 0},
    {"cam%u: recording segment %u closed", 3, 99999, 0},
};

static const struct gen_template warn_templates[] = {
    {"radio: %u retransmits on channel %u", 500, 165, LINUX_EAGAIN},
    {"thermal: motor%u at %u C, above soft limit", 7, 120, 0},
    {"power: rail %u sagged to %u mV", 7, 26000, 0},
    {"gps: hdop %u.%u, position degraded", 50, 9, 0},
    {"mem: pool %u at %u percent of capacity", 15, 100, LINUX_ENOMEM},
};

static const struct gen_template error_templates[] = {
    {"i2c%u: transfer to device %u timed out", 3, 127, LINUX_ETIMEDOUT},
    {"esc%u: lost sync, %u frames dropped", 7, 10000, LINUX_EPROTO},
    {"mmc%u: write error at block %u", 1, 999999, LINUX_EIO},
    {"gps: no fix for %u s, %u satellites in view", 3600, 32, LINUX_ENODATA},
    {"spi%u: device %u busy, request dropped", 3, 15, LINUX_EBUSY},
};

static const struct gen_template critical_templates[] = {
    {"motor%u: overcurrent %u mA, output disabled", 7, 99999, LINUX_EIO},
    {"power: cell %u at %u mV, below cutoff", 5, 4200, LINUX_ERANGE},
    {"watchdog: task %u stalled for %u ms", 4095, 60000, LINUX_ETIMEDOUT},
    {"imu%u: device lost after %u failed reads", 1, 1000, LINUX_ENODEV},
};

#define COUNT(a) (sizeof(a) / sizeof((a)[0]))

const struct gen_template *gen_templates(uint8_t level, size_t *count) {
    switch (level) {
    case KERNEL_LOG_DEBUG:
        *count = COUNT(debug_templates);
        return debug_templates;
    case KERNEL_LOG_INFO:
        *count = COUNT(info_templates);
        return info_templates;
    case KERNEL_LOG_WARN:
        *count = COUNT(warn_templates);
        return warn_templates;
    case KERNEL_LOG_ERROR:
        *count = COUNT(error_templates);
        return error_templates;
    case KERNEL_LOG_CRITICAL:
        *count = COUNT(critical_templates);
        return critical_templates;
    default:
        *count = 0;
        return NULL;
    }
}

#define LEVELS (KERNEL_LOG_CRITICAL + 1)

/* Mostly DEBUG and INFO, some WARN, rare ERROR and CRITICAL. */
static const uint16_t normal_weights[LEVELS] = {500, 350, 100, 40, 10};
/* A failing subsystem: errors, with a quarter of them critical. */
static const uint16_t error_weights[LEVELS] = {0, 0, 0, 750, 250};

const uint16_t *gen_level_weights(enum gen_mode mode) {
    return mode == GEN_MODE_ERROR ? error_weights : normal_weights;
}

static uint8_t pick_level(struct gen_rng *r, enum gen_mode mode) {
    const uint16_t *w = gen_level_weights(mode);
    uint32_t x = gen_rng_below(r, 1000);
    uint8_t level = 0;
    while (x >= w[level]) {
        x -= w[level];
        level++;
    }
    return level;
}

/* Starts a new flow of len records. Flow IDs count up and skip 0. */
static void new_flow(struct gen *g, uint32_t len) {
    if (++g->flow_id == 0) g->flow_id = 1;
    g->flow_left = len;
}

void gen_init(struct gen *g, uint64_t seed, double rate) {
    memset(g, 0, sizeof(*g));
    gen_rng_seed(&g->rng, seed);
    gen_rng_seed(&g->timing, seed ^ 0x6a09e667f3bcc909ULL);
    g->rate = rate;
    g->mode = GEN_MODE_NORMAL;
    /* Start flow IDs at a seeded point so drones don't all count from 1. */
    g->flow_id = (uint32_t)gen_rng_next(&g->rng);
}

enum gen_mode gen_mode_at(struct gen *g, uint64_t now) {
    if (g->mode != GEN_MODE_NORMAL && now >= g->mode_until) {
        g->mode = GEN_MODE_NORMAL;
        g->flow_left = 0; /* the episode's flow ends with it */
    }
    return g->mode;
}

enum gen_control_result gen_control(struct gen *g, char c, uint64_t now) {
    switch (c) {
    case 'n':
        g->mode_until = now; /* ends any episode or storm at once */
        gen_mode_at(g, now);
        return GEN_CONTROL_OK;
    case 'e':
        g->mode = GEN_MODE_ERROR;
        g->mode_until = now + GEN_ERROR_EPISODE_NS;
        /* One failing operation: the whole episode shares a flow. */
        new_flow(g, UINT32_MAX);
        return GEN_CONTROL_OK;
    case 's':
        if (g->mode == GEN_MODE_ERROR) g->flow_left = 0;
        g->mode = GEN_MODE_STORM;
        g->mode_until = now + GEN_STORM_NS;
        return GEN_CONTROL_OK;
    case 'q':
        return GEN_CONTROL_QUIT;
    case ' ':
    case '\t':
    case '\r':
    case '\n':
        return GEN_CONTROL_IGNORED;
    default:
        return GEN_CONTROL_UNKNOWN;
    }
}

void gen_next(struct gen *g, uint64_t now, uint64_t wall_ns, struct kernel_log *out) {
    enum gen_mode mode = gen_mode_at(g, now);
    if (g->flow_left == 0) new_flow(g, 1 + gen_rng_below(&g->rng, GEN_MAX_FLOW_LEN));
    g->flow_left--;

    uint8_t level = pick_level(&g->rng, mode);
    size_t n;
    const struct gen_template *templates = gen_templates(level, &n);
    const struct gen_template *t = &templates[gen_rng_below(&g->rng, (uint32_t)n)];
    unsigned a = gen_rng_below(&g->rng, t->a_max + 1);
    unsigned b = gen_rng_below(&g->rng, t->b_max + 1);

    memset(out, 0, sizeof(*out)); /* zero the padding and the unused message bytes */
    out->timestamp = wall_ns;
    out->log_level = level;
    out->error_code = t->error_code;
    out->flow_id = g->flow_id;
#if defined(__GNUC__)
#pragma GCC diagnostic push
#pragma GCC diagnostic ignored "-Wformat-nonliteral"
#endif
    /* Safe: every template has exactly two %u (checked by the C tests). */
    snprintf(out->message, sizeof(out->message), t->fmt, a, b);
#if defined(__GNUC__)
#pragma GCC diagnostic pop
#endif
}

uint64_t gen_interval_ns(struct gen *g, uint64_t now) {
    double rate = g->rate;
    switch (gen_mode_at(g, now)) {
    case GEN_MODE_ERROR:
        rate *= GEN_ERROR_RATE_FACTOR;
        break;
    case GEN_MODE_STORM:
        rate *= GEN_STORM_RATE_FACTOR;
        break;
    case GEN_MODE_NORMAL:
        break;
    }
    double mean_ns = 1e9 / rate;
    /* 53 random bits give a uniform double in [0, 1). */
    double u = (double)(gen_rng_next(&g->timing) >> 11) / 9007199254740992.0;
    return (uint64_t)(mean_ns * (0.5 + u));
}

static int parse_rate(const char *s, double *out) {
    char *end;
    errno = 0;
    double v = strtod(s, &end);
    if (errno != 0 || end == s || *end != '\0' || !isfinite(v) || v < GEN_MIN_RATE || v > GEN_MAX_RATE) return -1;
    *out = v;
    return 0;
}

static int parse_seed(const char *s, uint64_t *out) {
    char *end;
    if (*s < '0' || *s > '9') return -1; /* strtoull would accept "-1" and " 1" */
    errno = 0;
    unsigned long long v = strtoull(s, &end, 10);
    if (errno != 0 || *end != '\0') return -1;
    *out = (uint64_t)v;
    return 0;
}

int gen_parse_args(int argc, char **argv, struct gen_options *opt, char *err, size_t err_len) {
    memset(opt, 0, sizeof(*opt));
    opt->rate = GEN_DEFAULT_RATE;
    for (int i = 1; i < argc; i++) {
        const char *arg = argv[i];
        int is_rate = strcmp(arg, "--rate") == 0;
        if (is_rate || strcmp(arg, "--seed") == 0) {
            if (i + 1 >= argc) {
                snprintf(err, err_len, "%s needs a value", arg);
                return -1;
            }
            const char *val = argv[++i];
            if (is_rate && parse_rate(val, &opt->rate) != 0) {
                snprintf(err, err_len, "--rate must be events per second in [%g, %g]: %s", GEN_MIN_RATE, GEN_MAX_RATE, val);
                return -1;
            }
            if (!is_rate) {
                if (parse_seed(val, &opt->seed) != 0) {
                    snprintf(err, err_len, "--seed must be an unsigned 64-bit integer: %s", val);
                    return -1;
                }
                opt->seed_set = 1;
            }
        } else if (strncmp(arg, "--", 2) == 0) {
            snprintf(err, err_len, "unknown flag %s", arg);
            return -1;
        } else if (opt->socket_path == NULL) {
            opt->socket_path = arg;
        } else {
            snprintf(err, err_len, "unexpected argument %s", arg);
            return -1;
        }
    }
    if (opt->socket_path == NULL) {
        snprintf(err, err_len, "missing socket path");
        return -1;
    }
    return 0;
}
