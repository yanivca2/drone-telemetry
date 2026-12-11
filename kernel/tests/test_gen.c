#define _POSIX_C_SOURCE 200809L /* strnlen on glibc */

/* The generator's templates, level mix, flows, rate and control channel (gen.h). */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "gen.h"
#include "test.h"

#define SEC (1000ULL * 1000 * 1000)
#define T0 (100 * SEC) /* an arbitrary monotonic start time */

/* Counts the conversions in fmt: exactly two %u, nothing else. */
static int is_two_u_format(const char *fmt) {
    int u = 0;
    for (const char *p = strchr(fmt, '%'); p != NULL; p = strchr(p + 1, '%')) {
        if (p[1] != 'u') return 0;
        u++;
    }
    return u == 2;
}

TEST(rng_is_deterministic_for_a_seed) {
    struct gen_rng a, b, c;
    gen_rng_seed(&a, 42);
    gen_rng_seed(&b, 42);
    gen_rng_seed(&c, 43);
    int differ = 0;
    for (int i = 0; i < 100; i++) {
        uint64_t x = gen_rng_next(&a);
        CHECK(x == gen_rng_next(&b));
        if (x != gen_rng_next(&c)) differ = 1;
    }
    CHECK(differ);
}

TEST(rng_below_stays_in_range_and_reaches_both_ends) {
    struct gen_rng r;
    gen_rng_seed(&r, 1);
    int seen[10] = {0};
    for (int i = 0; i < 10000; i++) {
        uint32_t x = gen_rng_below(&r, 10);
        CHECK(x < 10);
        if (x < 10) seen[x]++;
    }
    for (int i = 0; i < 10; i++) CHECK(seen[i] > 800 && seen[i] < 1200);
    CHECK_EQ_INT(gen_rng_below(&r, 1), 0);
}

TEST(every_level_has_templates_that_fit_the_message) {
    for (uint8_t level = KERNEL_LOG_DEBUG; level <= KERNEL_LOG_CRITICAL; level++) {
        size_t n;
        const struct gen_template *t = gen_templates(level, &n);
        CHECK(t != NULL);
        CHECK(n >= 4);
        for (size_t i = 0; i < n; i++) {
            if (!is_two_u_format(t[i].fmt)) {
                test_fail(__FILE__, __LINE__, "template \"%s\" must have exactly two %%u", t[i].fmt);
                continue;
            }
            /* The widest rendering still leaves room for the terminating NUL. */
            char buf[256];
#pragma GCC diagnostic push
#pragma GCC diagnostic ignored "-Wformat-nonliteral"
            int len = snprintf(buf, sizeof(buf), t[i].fmt, t[i].a_max, t[i].b_max);
#pragma GCC diagnostic pop
            CHECK(len > 0 && len < KERNEL_LOG_MESSAGE_LEN);
        }
    }
}

TEST(error_codes_follow_the_level) {
    for (uint8_t level = KERNEL_LOG_DEBUG; level <= KERNEL_LOG_CRITICAL; level++) {
        size_t n;
        const struct gen_template *t = gen_templates(level, &n);
        for (size_t i = 0; i < n; i++) {
            if (level <= KERNEL_LOG_INFO) CHECK_EQ_INT(t[i].error_code, 0);
            if (level >= KERNEL_LOG_ERROR) CHECK(t[i].error_code > 0);
            CHECK(t[i].error_code >= 0 && t[i].error_code < 4096);
        }
    }
}

TEST(unknown_level_has_no_templates) {
    size_t n = 99;
    CHECK(gen_templates(KERNEL_LOG_CRITICAL + 1, &n) == NULL);
    CHECK_EQ_INT(n, 0);
}

TEST(level_weights_sum_to_one_thousand) {
    enum gen_mode modes[] = {GEN_MODE_NORMAL, GEN_MODE_ERROR, GEN_MODE_STORM};
    for (size_t m = 0; m < 3; m++) {
        const uint16_t *w = gen_level_weights(modes[m]);
        int sum = 0;
        for (int l = 0; l <= KERNEL_LOG_CRITICAL; l++) sum += w[l];
        CHECK_EQ_INT(sum, 1000);
    }
}

/* Draws n records at a fixed time and counts them by level. */
static void count_levels(struct gen *g, uint64_t now, int n, int counts[KERNEL_LOG_CRITICAL + 1]) {
    memset(counts, 0, sizeof(int) * (KERNEL_LOG_CRITICAL + 1));
    for (int i = 0; i < n; i++) {
        struct kernel_log rec;
        gen_next(g, now, 0, &rec);
        CHECK(rec.log_level <= KERNEL_LOG_CRITICAL);
        if (rec.log_level <= KERNEL_LOG_CRITICAL) counts[rec.log_level]++;
    }
}

TEST(normal_mix_is_mostly_debug_and_info_with_rare_errors_and_no_critical) {
    struct gen g;
    gen_init(&g, 7, 5);
    int c[KERNEL_LOG_CRITICAL + 1];
    const int n = 100000;
    count_levels(&g, T0, n, c);
    const uint16_t *w = gen_level_weights(GEN_MODE_NORMAL);
    for (int l = 0; l <= KERNEL_LOG_CRITICAL; l++) {
        /* Within 10% (relative) of the weight, plus one per mille. */
        int want = n / 1000 * w[l];
        int slack = want / 10 + n / 1000;
        if (c[l] < want - slack || c[l] > want + slack)
            test_fail(__FILE__, __LINE__, "level %d: %d of %d, want about %d", l, c[l], n, want);
    }
    CHECK(c[KERNEL_LOG_DEBUG] + c[KERNEL_LOG_INFO] > n * 8 / 10);
    CHECK(c[KERNEL_LOG_ERROR] + c[KERNEL_LOG_CRITICAL] < n / 10);
    CHECK(c[KERNEL_LOG_CRITICAL] == 0); /* only in error episodes */
}

TEST(records_fill_every_field_and_zero_the_rest) {
    struct gen g;
    gen_init(&g, 3, 5);
    for (int i = 0; i < 1000; i++) {
        struct kernel_log rec;
        memset(&rec, 0xAB, sizeof(rec));
        gen_next(&g, T0, 1234567890123ULL + (uint64_t)i, &rec);
        CHECK(rec.timestamp == 1234567890123ULL + (uint64_t)i);
        CHECK(rec.flow_id != 0);
        size_t len = strnlen(rec.message, sizeof(rec.message));
        CHECK(len > 0 && len < sizeof(rec.message));
        for (size_t j = len; j < sizeof(rec.message); j++) CHECK(rec.message[j] == 0);
        const unsigned char *raw = (const unsigned char *)&rec;
        for (size_t j = offsetof(struct kernel_log, log_level) + 1; j < offsetof(struct kernel_log, error_code); j++)
            CHECK(raw[j] == 0);
        if (rec.log_level <= KERNEL_LOG_INFO) CHECK_EQ_INT(rec.error_code, 0);
        if (rec.log_level >= KERNEL_LOG_ERROR) CHECK(rec.error_code > 0);
    }
}

TEST(same_seed_gives_the_same_records) {
    struct gen a, b;
    gen_init(&a, 99, 5);
    gen_init(&b, 99, 5);
    for (int i = 0; i < 500; i++) {
        struct kernel_log ra, rb;
        gen_next(&a, T0, 1, &ra);
        gen_next(&b, T0, 1, &rb);
        CHECK(memcmp(&ra, &rb, sizeof(ra)) == 0);
        CHECK(gen_interval_ns(&a, T0) == gen_interval_ns(&b, T0));
    }
}

TEST(records_do_not_depend_on_interval_draws) {
    struct gen a, b;
    gen_init(&a, 41, 5);
    gen_init(&b, 41, 5);
    for (int i = 0; i < 200; i++) {
        struct kernel_log ra, rb;
        gen_next(&a, T0, 1, &ra);
        gen_next(&b, T0, 1, &rb);
        for (int k = 0; k < i % 3; k++) gen_interval_ns(&b, T0);
        CHECK(memcmp(&ra, &rb, sizeof(ra)) == 0);
    }
}

TEST(slowest_rate_interval_fits) {
    struct gen g;
    gen_init(&g, 43, GEN_MIN_RATE);
    for (int i = 0; i < 1000; i++) CHECK(gen_interval_ns(&g, T0) < 150 * SEC);
}

TEST(normal_flows_group_one_to_eight_records) {
    struct gen g;
    gen_init(&g, 5, 5);
    struct kernel_log rec;
    gen_next(&g, T0, 0, &rec);
    uint32_t flow = rec.flow_id;
    int run = 1, flows = 0, longest = 0;
    for (int i = 0; i < 10000; i++) {
        gen_next(&g, T0, 0, &rec);
        if (rec.flow_id == flow) {
            run++;
            continue;
        }
        CHECK(rec.flow_id == flow + 1);
        CHECK(run >= 1 && run <= GEN_MAX_FLOW_LEN);
        if (run > longest) longest = run;
        flows++;
        flow = rec.flow_id;
        run = 1;
    }
    CHECK(flows > 1000);
    CHECK_EQ_INT(longest, GEN_MAX_FLOW_LEN);
}

TEST(flow_ids_skip_zero_when_they_wrap) {
    struct gen g;
    gen_init(&g, 5, 5);
    g.flow_id = UINT32_MAX;
    g.flow_left = 0;
    struct kernel_log rec;
    gen_next(&g, T0, 0, &rec);
    CHECK_EQ_INT(rec.flow_id, 1);
}

TEST(error_episode_is_errors_and_criticals_in_one_flow_until_it_ends) {
    struct gen g;
    gen_init(&g, 11, 5);
    CHECK_EQ_INT(gen_control(&g, 'e', T0), GEN_CONTROL_OK);
    CHECK_EQ_INT(gen_mode_at(&g, T0), GEN_MODE_ERROR);

    struct kernel_log rec;
    gen_next(&g, T0, 0, &rec);
    uint32_t flow = rec.flow_id;
    int crit = 0;
    for (int i = 0; i < 2000; i++) {
        gen_next(&g, T0 + GEN_ERROR_EPISODE_NS - 1, 0, &rec);
        CHECK(rec.log_level == KERNEL_LOG_ERROR || rec.log_level == KERNEL_LOG_CRITICAL);
        CHECK(rec.error_code > 0);
        CHECK(rec.flow_id == flow);
        crit += rec.log_level == KERNEL_LOG_CRITICAL;
    }
    CHECK(crit > 300 && crit < 700); /* about a quarter */

    /* The episode ends by itself, and its flow with it. */
    CHECK_EQ_INT(gen_mode_at(&g, T0 + GEN_ERROR_EPISODE_NS), GEN_MODE_NORMAL);
    int c[KERNEL_LOG_CRITICAL + 1];
    count_levels(&g, T0 + GEN_ERROR_EPISODE_NS, 1000, c);
    CHECK(c[KERNEL_LOG_DEBUG] > 300);
    gen_next(&g, T0 + GEN_ERROR_EPISODE_NS, 0, &rec);
    CHECK(rec.flow_id != flow);
}

TEST(storm_keeps_the_mix_and_multiplies_the_rate_for_ten_seconds) {
    struct gen g;
    gen_init(&g, 13, 5);
    CHECK_EQ_INT(gen_control(&g, 's', T0), GEN_CONTROL_OK);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + GEN_STORM_NS - 1), GEN_MODE_STORM);
    int c[KERNEL_LOG_CRITICAL + 1];
    count_levels(&g, T0 + 1, 10000, c);
    CHECK(c[KERNEL_LOG_DEBUG] > 4000);
    CHECK(c[KERNEL_LOG_ERROR] > 0);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + GEN_STORM_NS), GEN_MODE_NORMAL);
}

/* The mean interval over many draws, in ns. */
static double mean_interval(struct gen *g, uint64_t now) {
    double sum = 0;
    const int n = 20000;
    for (int i = 0; i < n; i++) {
        uint64_t d = gen_interval_ns(g, now);
        sum += (double)d;
    }
    return sum / n;
}

TEST(interval_averages_one_over_the_rate_in_each_mode) {
    struct gen g;
    gen_init(&g, 17, 5);
    double normal = mean_interval(&g, T0);
    CHECK(normal > 0.19e9 && normal < 0.21e9);

    gen_control(&g, 'e', T0);
    double error = mean_interval(&g, T0);
    CHECK(error > normal / GEN_ERROR_RATE_FACTOR * 0.95 && error < normal / GEN_ERROR_RATE_FACTOR * 1.05);

    gen_control(&g, 's', T0);
    double storm = mean_interval(&g, T0);
    CHECK(storm > normal / GEN_STORM_RATE_FACTOR * 0.95 && storm < normal / GEN_STORM_RATE_FACTOR * 1.05);
}

TEST(interval_stays_within_half_and_one_and_a_half_of_the_mean) {
    struct gen g;
    gen_init(&g, 19, 10);
    for (int i = 0; i < 10000; i++) {
        uint64_t d = gen_interval_ns(&g, T0);
        CHECK(d >= 50000000ULL && d < 150000000ULL);
    }
}

TEST(control_n_ends_an_episode_or_storm_at_once) {
    struct gen g;
    gen_init(&g, 23, 5);
    gen_control(&g, 'e', T0);
    CHECK_EQ_INT(gen_control(&g, 'n', T0 + 1), GEN_CONTROL_OK);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + 1), GEN_MODE_NORMAL);
    CHECK_EQ_INT(g.flow_left, 0);

    gen_control(&g, 's', T0 + 2);
    gen_control(&g, 'n', T0 + 3);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + 3), GEN_MODE_NORMAL);
}

TEST(control_n_in_normal_mode_keeps_the_current_flow) {
    struct gen g;
    gen_init(&g, 29, 5);
    g.flow_left = 0;
    struct kernel_log rec;
    gen_next(&g, T0, 0, &rec);
    uint32_t left = g.flow_left;
    gen_control(&g, 'n', T0);
    CHECK_EQ_INT(g.flow_left, left);
}

TEST(latest_control_wins) {
    struct gen g;
    gen_init(&g, 31, 5);
    gen_control(&g, 's', T0);
    gen_control(&g, 'e', T0 + 1);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + 1), GEN_MODE_ERROR);
    /* The episode runs its own length from when it started. */
    CHECK_EQ_INT(gen_mode_at(&g, T0 + GEN_ERROR_EPISODE_NS), GEN_MODE_ERROR);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + 1 + GEN_ERROR_EPISODE_NS), GEN_MODE_NORMAL);

    gen_control(&g, 'e', T0 + 10 * SEC);
    struct kernel_log rec;
    gen_next(&g, T0 + 10 * SEC, 0, &rec);
    uint32_t episode_flow = rec.flow_id;
    gen_control(&g, 's', T0 + 11 * SEC);
    CHECK_EQ_INT(gen_mode_at(&g, T0 + 11 * SEC), GEN_MODE_STORM);
    gen_next(&g, T0 + 11 * SEC, 0, &rec);
    CHECK(rec.flow_id != episode_flow);

    /* A second e starts a new episode in a new flow. */
    gen_control(&g, 'e', T0 + 12 * SEC);
    gen_next(&g, T0 + 12 * SEC, 0, &rec);
    uint32_t first = rec.flow_id;
    gen_control(&g, 'e', T0 + 13 * SEC);
    gen_next(&g, T0 + 13 * SEC, 0, &rec);
    CHECK(rec.flow_id != first);
}

TEST(control_q_quits_whitespace_is_ignored_and_the_rest_is_unknown) {
    struct gen g;
    gen_init(&g, 37, 5);
    CHECK_EQ_INT(gen_control(&g, 'q', T0), GEN_CONTROL_QUIT);
    const char ws[] = " \t\r\n";
    for (size_t i = 0; i < sizeof(ws) - 1; i++) CHECK_EQ_INT(gen_control(&g, ws[i], T0), GEN_CONTROL_IGNORED);
    CHECK_EQ_INT(gen_control(&g, 'x', T0), GEN_CONTROL_UNKNOWN);
    CHECK_EQ_INT(gen_control(&g, 'E', T0), GEN_CONTROL_UNKNOWN);
    CHECK_EQ_INT(gen_mode_at(&g, T0), GEN_MODE_NORMAL);
}

/* Parses a NULL-terminated argument list. */
static int parse(struct gen_options *opt, char *err, char **args) {
    int argc = 0;
    while (args[argc] != NULL) argc++;
    return gen_parse_args(argc, args, opt, err, 160);
}

TEST(args_default_to_the_default_rate_and_no_seed) {
    struct gen_options opt;
    char err[160] = "";
    char *args[] = {"mockgen", "/tmp/k.sock", NULL};
    CHECK_EQ_INT(parse(&opt, err, args), 0);
    CHECK_EQ_STR(opt.path, "/tmp/k.sock");
    CHECK(opt.rate == GEN_DEFAULT_RATE);
    CHECK_EQ_INT(opt.seed_set, 0);
}

TEST(args_accept_rate_and_seed_in_any_order) {
    struct gen_options opt;
    char err[160] = "";
    char *args[] = {"mockgen", "--seed", "18446744073709551615", "/tmp/k.sock", "--rate", "2.5", NULL};
    CHECK_EQ_INT(parse(&opt, err, args), 0);
    CHECK_EQ_STR(opt.path, "/tmp/k.sock");
    CHECK(opt.rate == 2.5);
    CHECK(opt.seed == UINT64_MAX);
    CHECK_EQ_INT(opt.seed_set, 1);

    char *max[] = {"mockgen", "--rate", "1000", "s", NULL};
    CHECK_EQ_INT(parse(&opt, err, max), 0);
    CHECK(opt.rate == GEN_MAX_RATE);
    char *min[] = {"mockgen", "--rate", "0.01", "s", NULL};
    CHECK_EQ_INT(parse(&opt, err, min), 0);
    CHECK(opt.rate == GEN_MIN_RATE);
}

TEST(args_reject_bad_input_with_a_message) {
    struct {
        char *args[8];
        const char *want;
    } cases[] = {
        {{"mockgen", NULL}, "missing socket path"},
        {{"mockgen", "a", "b", NULL}, "unexpected argument b"},
        {{"mockgen", "--verbose", "a", NULL}, "unknown flag --verbose"},
        {{"mockgen", "a", "--rate", NULL}, "--rate needs a value"},
        {{"mockgen", "a", "--seed", NULL}, "--seed needs a value"},
        {{"mockgen", "--rate", "0", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "0.001", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "1e-300", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "-1", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "1000.5", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "5/s", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "nan", "a", NULL}, "--rate must be"},
        {{"mockgen", "--rate", "1e999", "a", NULL}, "--rate must be"},
        {{"mockgen", "--seed", "-1", "a", NULL}, "--seed must be"},
        {{"mockgen", "--seed", " 1", "a", NULL}, "--seed must be"},
        {{"mockgen", "--seed", "12x", "a", NULL}, "--seed must be"},
        {{"mockgen", "--seed", "18446744073709551616", "a", NULL}, "--seed must be"},
        {{"mockgen", "--golden", "10", "f", NULL}, "--golden needs --seed"},
        {{"mockgen", "--golden", "10", "--seed", "1", NULL}, "missing output file"},
        {{"mockgen", "--golden", "0", "--seed", "1", "f", NULL}, "--golden must be"},
        {{"mockgen", "--golden", "1000001", "--seed", "1", "f", NULL}, "--golden must be"},
        {{"mockgen", "--golden", "x", "--seed", "1", "f", NULL}, "--golden must be"},
        {{"mockgen", "f", "--golden", NULL}, "--golden needs a value"},
    };
    for (size_t i = 0; i < sizeof(cases) / sizeof(cases[0]); i++) {
        struct gen_options opt;
        char err[160] = "";
        CHECK_EQ_INT(parse(&opt, err, cases[i].args), -1);
        if (strncmp(err, cases[i].want, strlen(cases[i].want)) != 0)
            test_fail(__FILE__, __LINE__, "case %zu: error \"%s\", want prefix \"%s\"", i, err, cases[i].want);
    }
}

TEST(args_accept_golden_with_a_seed) {
    struct gen_options opt;
    char err[160] = "";
    char *args[] = {"mockgen", "--golden", "200", "--seed", "42", "out.bin", NULL};
    CHECK_EQ_INT(parse(&opt, err, args), 0);
    CHECK_EQ_INT(opt.golden, 200);
    CHECK_EQ_STR(opt.path, "out.bin");
    char *max[] = {"mockgen", "--golden", "1000000", "--seed", "0", "f", NULL};
    CHECK_EQ_INT(parse(&opt, err, max), 0);
    CHECK_EQ_INT(opt.golden, GEN_MAX_GOLDEN);
}

TEST(level_names_match_the_contract) {
    CHECK_EQ_STR(gen_level_name(KERNEL_LOG_DEBUG), "DEBUG");
    CHECK_EQ_STR(gen_level_name(KERNEL_LOG_INFO), "INFO");
    CHECK_EQ_STR(gen_level_name(KERNEL_LOG_WARN), "WARN");
    CHECK_EQ_STR(gen_level_name(KERNEL_LOG_ERROR), "ERROR");
    CHECK_EQ_STR(gen_level_name(KERNEL_LOG_CRITICAL), "CRITICAL");
    CHECK_EQ_STR(gen_level_name(5), "UNKNOWN");
    CHECK_EQ_STR(gen_level_name(255), "UNKNOWN");
}

static struct kernel_log record(uint64_t ts, uint8_t level, int32_t code, uint32_t flow, const char *msg) {
    struct kernel_log rec;
    memset(&rec, 0, sizeof(rec));
    rec.timestamp = ts;
    rec.log_level = level;
    rec.error_code = code;
    rec.flow_id = flow;
    memcpy(rec.message, msg, strnlen(msg, sizeof(rec.message)));
    return rec;
}

TEST(json_has_every_field_with_millisecond_utc_time) {
    /* 2026-12-07T10:41:03.120999999Z: truncated, not rounded. */
    struct kernel_log rec = record(1796640063120999999ULL, KERNEL_LOG_ERROR, 110, 4294967295u, "dma timeout");
    char buf[1024];
    int n = gen_format_json(&rec, buf, sizeof(buf));
    CHECK_EQ_STR(buf, "{\"timestamp\":\"2026-12-07T10:41:03.120Z\",\"timestamp_ns\":1796640063120999999,"
                      "\"level\":\"ERROR\",\"error_code\":110,\"flow_id\":4294967295,\"message\":\"dma timeout\"}");
    CHECK_EQ_INT(n, (long long)strlen(buf));

    struct kernel_log neg = record(0, 9, -5, 0, "");
    gen_format_json(&neg, buf, sizeof(buf));
    CHECK_EQ_STR(buf, "{\"timestamp\":\"1970-01-01T00:00:00.000Z\",\"timestamp_ns\":0,\"level\":\"UNKNOWN\","
                      "\"error_code\":-5,\"flow_id\":0,\"message\":\"\"}");
}

TEST(json_refuses_timestamps_go_cannot_represent) {
    char buf[1024];
    struct kernel_log last = record((uint64_t)INT64_MAX, 1, 0, 1, "x");
    CHECK(gen_format_json(&last, buf, sizeof(buf)) > 0);
    struct kernel_log beyond = record((uint64_t)INT64_MAX + 1, 1, 0, 1, "x");
    CHECK_EQ_INT(gen_format_json(&beyond, buf, sizeof(buf)), -1);
}

/* The message part of the JSON for msg (len bytes, NULs allowed). */
static const char *json_message(const char *msg, size_t len, char *buf, size_t buf_len) {
    struct kernel_log rec = record(0, 0, 0, 1, "");
    memcpy(rec.message, msg, len);
    gen_format_json(&rec, buf, buf_len);
    return strstr(buf, "\"message\":\"") + 11;
}

TEST(json_replaces_invalid_utf8_like_go) {
    char buf[1024];
    struct {
        const char *in;
        const char *want;
    } cases[] = {
        {"a\x80\x81\x82" "b", "a\\ufffdb\"}"},              /* one replacement per run */
        {"\xc3\xa9t\xc3\xa9", "\xc3\xa9t\xc3\xa9\"}"},      /* valid two-byte sequences stay */
        {"\xe2\x82\xac \xf0\x9f\x9a\x81", "\xe2\x82\xac \xf0\x9f\x9a\x81\"}"}, /* three and four bytes */
        {"\xc0\xaf", "\\ufffd\"}"},                        /* overlong */
        {"\xe0\x80\xaf", "\\ufffd\"}"},                    /* overlong, three bytes */
        {"\xed\xa0\x80", "\\ufffd\"}"},                    /* surrogate */
        {"\xf4\x90\x80\x80", "\\ufffd\"}"},                /* above U+10FFFF */
        {"\xf0\x80\x80\x80", "\\ufffd\"}"},                /* overlong, four bytes */
        {"\xf5\x80", "\\ufffd\"}"},                        /* never a lead byte */
        {"\xe2\x28\xa1", "\\ufffd(\\ufffd\"}"},            /* bad continuation, then ASCII */
        {"\xf0\x9f\x9a", "\\ufffd\"}"},                    /* cut short by the end */
        {"\xe2\x82\xac\xff", "\xe2\x82\xac\\ufffd\"}"},     /* valid, then invalid */
    };
    for (size_t i = 0; i < sizeof(cases) / sizeof(cases[0]); i++) {
        const char *got = json_message(cases[i].in, strlen(cases[i].in), buf, sizeof(buf));
        if (strcmp(got, cases[i].want) != 0)
            test_fail(__FILE__, __LINE__, "case %zu: got %s, want %s", i, got, cases[i].want);
    }
}

TEST(json_escapes_the_message_and_stops_at_its_end) {
    struct kernel_log rec = record(0, 0, 0, 1, "a\"b\\c\n\x01");
    char buf[1024];
    gen_format_json(&rec, buf, sizeof(buf));
    CHECK(strstr(buf, "\"message\":\"a\\\"b\\\\c\\u000a\\u0001\"}") != NULL);

    /* The message ends at its first NUL, whatever follows. */
    CHECK_EQ_STR(json_message("cut\0more", 8, buf, sizeof(buf)), "cut\"}");

    /* A message that fills the array has no NUL: all 108 bytes, no more. */
    memset(rec.message, 'x', sizeof(rec.message));
    gen_format_json(&rec, buf, sizeof(buf));
    const char *m = strstr(buf, "\"message\":\"") + 11;
    CHECK_EQ_INT(strspn(m, "x"), KERNEL_LOG_MESSAGE_LEN);
    CHECK_EQ_STR(m + KERNEL_LOG_MESSAGE_LEN, "\"}");
}

TEST(json_reports_a_buffer_that_is_too_small) {
    struct kernel_log rec = record(0, 1, 0, 1, "hello");
    char buf[200];
    int full = gen_format_json(&rec, buf, sizeof(buf));
    CHECK(full > 0);
    CHECK_EQ_INT(gen_format_json(&rec, buf, (size_t)full + 1), full);
    CHECK_EQ_INT(gen_format_json(&rec, buf, (size_t)full), -1);   /* no room for the NUL */
    CHECK_EQ_INT(gen_format_json(&rec, buf, 20), -1);            /* fails in the header */
    CHECK_EQ_INT(gen_format_json(&rec, buf, (size_t)full - 3), -1); /* fails in the message */
    CHECK_EQ_INT(gen_format_json(&rec, buf, 0), -1);
}

/* Reads a whole temporary file into a new buffer. */
static char *slurp(FILE *f, long *len) {
    fflush(f);
    *len = ftell(f);
    char *buf = calloc(1, (size_t)*len + 1);
    rewind(f);
    if (buf != NULL && fread(buf, 1, (size_t)*len, f) != (size_t)*len) *len = -1;
    return buf;
}

TEST(golden_output_is_reproducible_and_matches_its_json) {
    FILE *bin1 = tmpfile(), *json1 = tmpfile(), *bin2 = tmpfile(), *json2 = tmpfile();
    CHECK(bin1 && json1 && bin2 && json2);
    if (!(bin1 && json1 && bin2 && json2)) return;
    CHECK_EQ_INT(gen_write_golden(100, 42, 5, bin1, json1), 0);
    CHECK_EQ_INT(gen_write_golden(100, 42, 5, bin2, json2), 0);

    long lb1, lj1, lb2, lj2;
    char *b1 = slurp(bin1, &lb1), *j1 = slurp(json1, &lj1), *b2 = slurp(bin2, &lb2), *j2 = slurp(json2, &lj2);
    const int total = 100 + (int)gen_golden_edge_count();
    CHECK_EQ_INT(lb1, (long long)total * KERNEL_LOG_RECORD_SIZE);
    CHECK(lb1 == lb2 && memcmp(b1, b2, (size_t)lb1) == 0);
    CHECK(lj1 == lj2 && strcmp(j1, j2) == 0);

    /* One JSON line per record, each the formatting of that record. */
    CHECK(strncmp(j1, "[\n", 2) == 0);
    CHECK_EQ_STR(j1 + lj1 - 2, "]\n");
    const char *line = j1 + 2;
    int levels[KERNEL_LOG_CRITICAL + 1] = {0};
    for (int i = 0; i < total; i++) {
        struct kernel_log rec;
        memcpy(&rec, b1 + (size_t)i * KERNEL_LOG_RECORD_SIZE, sizeof(rec));
        char want[1024];
        int n = gen_format_json(&rec, want, sizeof(want));
        CHECK(n > 0 && strncmp(line, want, (size_t)n) == 0);
        CHECK_EQ_INT(line[n], i < total - 1 ? ',' : '\n');
        line = strchr(line, '\n') + 1;
        if (i < 100 && rec.log_level <= KERNEL_LOG_CRITICAL) levels[rec.log_level]++;
        if (i == 0) CHECK(rec.timestamp == GEN_GOLDEN_EPOCH_NS);
    }
    /* The error episode halfway through makes errors common. */
    for (int l = 0; l <= KERNEL_LOG_CRITICAL; l++) CHECK(levels[l] > 0);
    CHECK(levels[KERNEL_LOG_ERROR] + levels[KERNEL_LOG_CRITICAL] >= 20);

    /* The edge records follow: an unknown level, set padding, a full message. */
    const unsigned char *edges = (const unsigned char *)b1 + 100 * KERNEL_LOG_RECORD_SIZE;
    CHECK_EQ_INT(edges[8], 5);
    CHECK_EQ_INT(edges[KERNEL_LOG_RECORD_SIZE + 9], 0xFF);
    int full = 0;
    for (size_t i = 0; i < gen_golden_edge_count(); i++) {
        const char *m = (const char *)edges + i * KERNEL_LOG_RECORD_SIZE + 20;
        if (memchr(m, 0, KERNEL_LOG_MESSAGE_LEN) == NULL) full++;
    }
    CHECK_EQ_INT(full, 2);

    free(b1);
    free(j1);
    free(b2);
    free(j2);
    fclose(bin1);
    fclose(json1);
    fclose(bin2);
    fclose(json2);
}

TEST(golden_depends_on_the_seed) {
    FILE *a = tmpfile(), *b = tmpfile(), *j = tmpfile();
    CHECK(a && b && j);
    if (!(a && b && j)) return;
    gen_write_golden(10, 1, 5, a, j);
    gen_write_golden(10, 2, 5, b, j);
    long la, lb;
    char *ba = slurp(a, &la), *bb = slurp(b, &lb);
    CHECK(la == lb && memcmp(ba, bb, (size_t)la) != 0);
    free(ba);
    free(bb);
    fclose(a);
    fclose(b);
    fclose(j);
}

TEST(golden_reports_write_errors) {
    FILE *ro = tmpfile();
    CHECK(ro != NULL);
    if (ro == NULL) return;
    /* A stream opened read-only fails every write. */
    FILE *bad = fopen("/dev/null", "r");
    CHECK(bad != NULL);
    if (bad == NULL) return;
    CHECK_EQ_INT(gen_write_golden(3, 1, 5, ro, bad), -1); /* the JSON header */
    CHECK_EQ_INT(gen_write_golden(3, 1, 5, bad, ro), -1); /* the first record */
    fclose(bad);
    fclose(ro);
}
