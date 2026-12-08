/* The record layout the agent's decoder relies on (see kernel_log.h). */
#include <stddef.h>

#include "kernel_log.h"
#include "test.h"

TEST(record_is_128_bytes_with_documented_offsets) {
    CHECK_EQ_INT(sizeof(struct kernel_log), KERNEL_LOG_RECORD_SIZE);
    CHECK_EQ_INT(offsetof(struct kernel_log, timestamp), 0);
    CHECK_EQ_INT(offsetof(struct kernel_log, log_level), 8);
    CHECK_EQ_INT(offsetof(struct kernel_log, error_code), 12);
    CHECK_EQ_INT(offsetof(struct kernel_log, flow_id), 16);
    CHECK_EQ_INT(offsetof(struct kernel_log, message), 20);
    CHECK_EQ_INT(sizeof(((struct kernel_log *)0)->message), KERNEL_LOG_MESSAGE_LEN);
}

TEST(levels_have_stable_values) {
    CHECK_EQ_INT(KERNEL_LOG_DEBUG, 0);
    CHECK_EQ_INT(KERNEL_LOG_INFO, 1);
    CHECK_EQ_INT(KERNEL_LOG_WARN, 2);
    CHECK_EQ_INT(KERNEL_LOG_ERROR, 3);
    CHECK_EQ_INT(KERNEL_LOG_CRITICAL, 4);
}
