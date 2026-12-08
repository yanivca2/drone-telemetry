/*
 * A minimal C test framework. Each TEST registers itself at start-up; the
 * runner (runner.c) runs them all, or those whose name contains argv[1].
 *
 *   TEST(parses_header) {
 *       CHECK(ptr != NULL);
 *       CHECK_EQ_INT(record_size(), 64);
 *       CHECK_EQ_STR(level_name(2), "WARN");
 *   }
 *
 * A failed CHECK reports the file and line and marks the test failed; the
 * test keeps running so one run shows every failed check.
 */
#ifndef KERNEL_TESTS_TEST_H
#define KERNEL_TESTS_TEST_H

#include <string.h>

typedef void (*test_fn)(void);

void test_register(const char *name, test_fn fn);
void test_fail(const char *file, int line, const char *fmt, ...)
    __attribute__((format(printf, 3, 4)));

#define TEST(name)                                                        \
    static void name(void);                                               \
    __attribute__((constructor)) static void register_##name(void) {      \
        test_register(#name, name);                                       \
    }                                                                     \
    static void name(void)

#define CHECK(cond)                                                       \
    do {                                                                  \
        if (!(cond)) test_fail(__FILE__, __LINE__, "CHECK(%s)", #cond);   \
    } while (0)

#define CHECK_EQ_INT(got, want)                                           \
    do {                                                                  \
        long long got_ = (long long)(got), want_ = (long long)(want);     \
        if (got_ != want_)                                                \
            test_fail(__FILE__, __LINE__, "%s == %lld, want %lld", #got,  \
                      got_, want_);                                       \
    } while (0)

#define CHECK_EQ_STR(got, want)                                           \
    do {                                                                  \
        const char *got_ = (got), *want_ = (want);                        \
        if (got_ == NULL || want_ == NULL || strcmp(got_, want_) != 0)    \
            test_fail(__FILE__, __LINE__, "%s == \"%s\", want \"%s\"",    \
                      #got, got_ ? got_ : "(null)",                       \
                      want_ ? want_ : "(null)");                          \
    } while (0)

#endif
