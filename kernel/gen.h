/*
 * gen.h: the mock kernel's event generator, kept apart from mockgen's I/O so
 * the C tests can drive it directly.
 *
 * The generator picks each record's level from a weighted mix, fills the
 * message from a per-level template, and groups records into flows. Its mode
 * is set over mockgen's stdin control channel:
 *
 *   n  normal: the usual mix at the configured rate
 *   e  error episode: GEN_ERROR_EPISODE_NS of ERROR and CRITICAL records,
 *      all in one flow, at GEN_ERROR_RATE_FACTOR times the rate
 *   s  log storm: the usual mix at GEN_STORM_RATE_FACTOR times the rate for
 *      GEN_STORM_NS
 *   q  quit
 *
 * The latest command wins: `n` ends an episode or a storm early, and `e`
 * during a storm replaces it. Whitespace is ignored.
 *
 * All randomness comes from the seed: one stream for record content and one
 * for intervals, so a seed replays the same records whether or not intervals
 * are drawn between them (the golden files rely on this).
 */
#ifndef KERNEL_GEN_H
#define KERNEL_GEN_H

#include <stddef.h>
#include <stdint.h>

#include "kernel_log.h"

#define GEN_DEFAULT_RATE 5.0     /* events per second (KERNEL_LOG_RATE) */
#define GEN_MIN_RATE 0.01        /* --rate bounds, before mode factors */
#define GEN_MAX_RATE 1000.0
#define GEN_STORM_RATE_FACTOR 50 /* a log storm multiplies the rate by 50 ... */
#define GEN_STORM_NS (10ULL * 1000 * 1000 * 1000)        /* ... for 10 s */
#define GEN_ERROR_RATE_FACTOR 2
#define GEN_ERROR_EPISODE_NS (5ULL * 1000 * 1000 * 1000) /* 5 s */
#define GEN_MAX_FLOW_LEN 8 /* a normal flow groups 1 to 8 records */

/* splitmix64: small, fast and good enough for a simulation. */
struct gen_rng {
    uint64_t state;
};

void gen_rng_seed(struct gen_rng *r, uint64_t seed);
uint64_t gen_rng_next(struct gen_rng *r);
/* A value in [0, n); n must be > 0. */
uint32_t gen_rng_below(struct gen_rng *r, uint32_t n);

enum gen_mode {
    GEN_MODE_NORMAL,
    GEN_MODE_ERROR,
    GEN_MODE_STORM,
};

/* One message template: fmt holds exactly two %u conversions, filled with
 * values in [0, a_max] and [0, b_max]. */
struct gen_template {
    const char *fmt;
    unsigned a_max;
    unsigned b_max;
    int32_t error_code; /* a Linux errno value (positive); 0 for none */
};

/* The templates for a level, and their count (0 for an unknown level). */
const struct gen_template *gen_templates(uint8_t level, size_t *count);

/* The level mix of a mode, in parts per thousand, indexed by level. */
const uint16_t *gen_level_weights(enum gen_mode mode);

struct gen {
    struct gen_rng rng;       /* record content: levels, templates, values, flows */
    struct gen_rng timing;    /* intervals, kept apart so content never depends on them */
    double rate;              /* events per second in normal mode */
    enum gen_mode mode;
    uint64_t mode_until;      /* monotonic ns when an episode or storm ends */
    uint32_t flow_id;         /* the current flow; never 0 */
    uint32_t flow_left;       /* records left in the current flow */
};

void gen_init(struct gen *g, uint64_t seed, double rate);

/* The mode at monotonic time now; an episode or storm that has run its
 * course ends here and the generator is back to normal. */
enum gen_mode gen_mode_at(struct gen *g, uint64_t now);

enum gen_control_result {
    GEN_CONTROL_OK,      /* the mode changed (or stayed) as asked */
    GEN_CONTROL_IGNORED, /* whitespace */
    GEN_CONTROL_QUIT,    /* q: the caller should exit */
    GEN_CONTROL_UNKNOWN, /* anything else */
};

/* Applies one control character at monotonic time now. */
enum gen_control_result gen_control(struct gen *g, char c, uint64_t now);

/* Fills out with the next record: wall_ns is its timestamp, now (monotonic)
 * decides the mode. Padding and unused message bytes are zero. */
void gen_next(struct gen *g, uint64_t now, uint64_t wall_ns, struct kernel_log *out);

/* The delay before the next record at monotonic time now: uniform in
 * [0.5, 1.5) of the mode's mean interval, so the rate is right on average. */
uint64_t gen_interval_ns(struct gen *g, uint64_t now);

/* Command-line options of mockgen. */
struct gen_options {
    const char *socket_path;
    double rate;
    uint64_t seed;
    int seed_set; /* 0: no --seed given; the caller picks one */
};

/* Parses `mockgen [--rate <events/s>] [--seed <n>] <socket-path>`.
 * Returns 0, or -1 with a message in err. */
int gen_parse_args(int argc, char **argv, struct gen_options *opt, char *err, size_t err_len);

#define GEN_USAGE "usage: mockgen [--rate <events/s>] [--seed <n>] <socket-path>\n"

#endif /* KERNEL_GEN_H */
