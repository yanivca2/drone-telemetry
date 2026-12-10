/* The mock kernel's event generator; see gen.h. */
#define _POSIX_C_SOURCE 200809L

#include "gen.h"

#include <errno.h>
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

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

/* Mostly DEBUG and INFO, some WARN, rare ERROR (3 in 1,000: one per about
 * 5.5 minutes at 1 event a second), and CRITICAL only in error episodes. */
static const uint16_t normal_weights[LEVELS] = {500, 397, 100, 3, 0};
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

static int parse_seed(const char *s, uint64_t *out);

static int parse_count(const char *s, uint32_t *out) {
    uint64_t v;
    if (parse_seed(s, &v) != 0 || v == 0 || v > GEN_MAX_GOLDEN) return -1;
    *out = (uint32_t)v;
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
        int is_seed = strcmp(arg, "--seed") == 0;
        int is_golden = strcmp(arg, "--golden") == 0;
        if (is_rate || is_seed || is_golden) {
            if (i + 1 >= argc) {
                snprintf(err, err_len, "%s needs a value", arg);
                return -1;
            }
            const char *val = argv[++i];
            if (is_rate && parse_rate(val, &opt->rate) != 0) {
                snprintf(err, err_len, "--rate must be events per second in [%g, %g]: %s", GEN_MIN_RATE, GEN_MAX_RATE, val);
                return -1;
            }
            if (is_seed && parse_seed(val, &opt->seed) != 0) {
                snprintf(err, err_len, "--seed must be an unsigned 64-bit integer: %s", val);
                return -1;
            }
            if (is_golden && parse_count(val, &opt->golden) != 0) {
                snprintf(err, err_len, "--golden must be a record count in [1, %d]: %s", GEN_MAX_GOLDEN, val);
                return -1;
            }
            if (is_seed) opt->seed_set = 1;
        } else if (strncmp(arg, "--", 2) == 0) {
            snprintf(err, err_len, "unknown flag %s", arg);
            return -1;
        } else if (opt->path == NULL) {
            opt->path = arg;
        } else {
            snprintf(err, err_len, "unexpected argument %s", arg);
            return -1;
        }
    }
    if (opt->path == NULL) {
        snprintf(err, err_len, "%s", opt->golden ? "missing output file" : "missing socket path");
        return -1;
    }
    if (opt->golden && !opt->seed_set) {
        snprintf(err, err_len, "--golden needs --seed, so the output is reproducible");
        return -1;
    }
    return 0;
}

const char *gen_level_name(uint8_t level) {
    static const char *const names[] = {"DEBUG", "INFO", "WARN", "ERROR", "CRITICAL"};
    return level <= KERNEL_LOG_CRITICAL ? names[level] : "UNKNOWN";
}

/* The length of the valid UTF-8 sequence at p (1 to 4 bytes), or 0 if the
 * bytes there are not one. Follows Go's unicode/utf8: no overlong forms, no
 * surrogates, nothing above U+10FFFF. */
static size_t utf8_valid_len(const unsigned char *p, size_t n) {
    unsigned char c = p[0];
    if (c < 0x80) return 1;
    size_t len;
    unsigned char lo = 0x80, hi = 0xBF; /* allowed range of the second byte */
    if (c >= 0xC2 && c <= 0xDF) {
        len = 2;
    } else if (c >= 0xE0 && c <= 0xEF) {
        len = 3;
        if (c == 0xE0) lo = 0xA0;
        if (c == 0xED) hi = 0x9F;
    } else if (c >= 0xF0 && c <= 0xF4) {
        len = 4;
        if (c == 0xF0) lo = 0x90;
        if (c == 0xF4) hi = 0x8F;
    } else {
        return 0;
    }
    if (n < len || p[1] < lo || p[1] > hi) return 0;
    for (size_t i = 2; i < len; i++) {
        if (p[i] < 0x80 || p[i] > 0xBF) return 0;
    }
    return len;
}

_Static_assert(sizeof(time_t) >= 8, "golden timestamps need a 64-bit time_t");

int gen_format_json(const struct kernel_log *rec, char *buf, size_t len) {
    time_t secs = (time_t)(rec->timestamp / 1000000000u);
    unsigned ms = (unsigned)(rec->timestamp % 1000000000u / 1000000u);
    struct tm tm;
    if (rec->timestamp > (uint64_t)INT64_MAX || gmtime_r(&secs, &tm) == NULL) return -1;

    size_t n = 0;
#define APPEND(...)                                                        \
    do {                                                                   \
        int w_ = snprintf(buf + n, len - n, __VA_ARGS__);                  \
        if (w_ < 0 || (size_t)w_ >= len - n) return -1;                    \
        n += (size_t)w_;                                                   \
    } while (0)

    if (len == 0) return -1;
    APPEND("{\"timestamp\":\"%04d-%02d-%02dT%02d:%02d:%02d.%03uZ\",\"timestamp_ns\":%llu,\"level\":\"%s\","
           "\"error_code\":%d,\"flow_id\":%u,\"message\":\"",
           tm.tm_year + 1900, tm.tm_mon + 1, tm.tm_mday, tm.tm_hour, tm.tm_min, tm.tm_sec, ms,
           (unsigned long long)rec->timestamp,
           gen_level_name(rec->log_level), (int)rec->error_code, (unsigned)rec->flow_id);
    const unsigned char *msg = (const unsigned char *)rec->message;
    size_t msg_len = strnlen(rec->message, sizeof(rec->message));
    int in_invalid = 0; /* inside a run of invalid UTF-8 bytes */
    for (size_t i = 0; i < msg_len;) {
        unsigned char c = msg[i];
        size_t valid = utf8_valid_len(msg + i, msg_len - i);
        if (valid == 0) {
            /* Like Go's strings.ToValidUTF8: one U+FFFD per run of invalid bytes. */
            if (!in_invalid) APPEND("\\ufffd");
            in_invalid = 1;
            i++;
            continue;
        }
        in_invalid = 0;
        if (c == '"' || c == '\\') {
            APPEND("\\%c", c);
        } else if (c < 0x20) {
            APPEND("\\u%04x", c);
        } else {
            APPEND("%.*s", (int)valid, (const char *)msg + i);
        }
        i += valid;
    }
    APPEND("\"}");
#undef APPEND
    return (int)n;
}

/* Hand-built records after the generated ones, for the decoder edge cases
 * the generator never produces. Timestamps stay below 2^63 ns, where Go's
 * time.Unix(0, ns) would wrap. */
static const char long_ascii[] = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
                                 "0123456789abcdefghijklmnopqrstuvwxyz0123456789!";
static const struct {
    uint64_t offset_ns; /* after GEN_GOLDEN_EPOCH_NS */
    uint8_t level;
    uint8_t padding;    /* written to every padding byte, which the decoder ignores */
    int32_t error_code;
    uint32_t flow_id;
    const char *message;
    size_t message_len; /* bytes of message copied (NULs included), at most the field's size */
} golden_edges[] = {
#define M(s) s, sizeof(s) - 1 /* a literal and its length, NULs included */
    {1, 5, 0, 0, 1, M("level 5 is unknown")},
    {2, 255, 0xFF, INT32_MIN, UINT32_MAX, M("level 255, padding set, extreme codes")},
    {123456789, KERNEL_LOG_INFO, 0, -1, 7, M("sub-millisecond time, negative code")},
    {3, KERNEL_LOG_DEBUG, 0, 0, 8, long_ascii, KERNEL_LOG_MESSAGE_LEN}, /* no NUL */
    {4, KERNEL_LOG_WARN, 0, 0, 9, M("cut here\0junk after the NUL")},
    {5, KERNEL_LOG_ERROR, 0, 5, 10,
     M("bad \x80\x81 run, \xc3\xa9 ok, \xed\xa0\x80 surrogate, \xf4\x90\x80\x80 too big, \xc0\xaf overlong")},
    {6, KERNEL_LOG_CRITICAL, 0, 5, 11, M("tab\there \"quoted\" back\\slash \x01")},
    {7, KERNEL_LOG_INFO, 0, 0, 12, M("")}, /* filled in by golden_edge */
#undef M
};

_Static_assert(sizeof(long_ascii) > KERNEL_LOG_MESSAGE_LEN, "long_ascii must fill the message");

#define GOLDEN_EDGES (sizeof(golden_edges) / sizeof(golden_edges[0]))

/* The edge record i; the last one fills the array and ends in a cut-off
 * three-byte sequence. */
static void golden_edge(size_t i, struct kernel_log *rec) {
    /* Fill everything, padding included, then set the fields: this works for
     * any layout of the header. */
    memset(rec, golden_edges[i].padding, sizeof(*rec));
    memset(rec->message, 0, sizeof(rec->message));
    rec->timestamp = GEN_GOLDEN_EPOCH_NS + golden_edges[i].offset_ns;
    rec->log_level = golden_edges[i].level;
    rec->error_code = golden_edges[i].error_code;
    rec->flow_id = golden_edges[i].flow_id;
    size_t len = golden_edges[i].message_len;
    memcpy(rec->message, golden_edges[i].message, len < sizeof(rec->message) ? len : sizeof(rec->message));
    if (i == GOLDEN_EDGES - 1) {
        memset(rec->message, 'y', sizeof(rec->message) - 2);
        rec->message[sizeof(rec->message) - 2] = (char)0xE2;
        rec->message[sizeof(rec->message) - 1] = (char)0x82;
    }
}

size_t gen_golden_edge_count(void) { return GOLDEN_EDGES; }

int gen_write_golden(uint32_t n, uint64_t seed, double rate, FILE *bin, FILE *json) {
    struct gen g;
    gen_init(&g, seed, rate);
    uint64_t now = 0; /* simulated monotonic time */
    char line[1024];
    if (fputs("[\n", json) == EOF) return -1;
    for (uint32_t i = 0; i < n; i++) {
        if (i == n / 2) gen_control(&g, 'e', now);
        struct kernel_log rec;
        gen_next(&g, now, GEN_GOLDEN_EPOCH_NS + now, &rec);
        int w = gen_format_json(&rec, line, sizeof(line));
        if (fwrite(&rec, sizeof(rec), 1, bin) != 1) return -1;
        if (w < 0 || fprintf(json, "%s,\n", line) < 0) return -1;
        now += gen_interval_ns(&g, now);
    }
    for (size_t i = 0; i < GOLDEN_EDGES; i++) {
        struct kernel_log rec;
        golden_edge(i, &rec);
        int w = gen_format_json(&rec, line, sizeof(line));
        if (fwrite(&rec, sizeof(rec), 1, bin) != 1) return -1;
        if (w < 0 || fprintf(json, "%s%s\n", line, i + 1 < GOLDEN_EDGES ? "," : "") < 0) return -1;
    }
    if (fputs("]\n", json) == EOF) return -1;
    return fflush(bin) == 0 && fflush(json) == 0 ? 0 : -1;
}
