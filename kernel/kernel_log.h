/*
 * kernel_log.h: one kernel log event, as the mock kernel generator writes it
 * to the drone agent.
 *
 * Framing: the generator writes whole records back to back on a Unix domain
 * stream socket, with no length prefix or delimiter. Every record is exactly
 * KERNEL_LOG_RECORD_SIZE bytes, in the host's byte order (little-endian on
 * every platform we build for). The reader reads one record at a time.
 *
 * Layout (128 bytes):
 *
 *   offset  size  field
 *        0     8  timestamp   nanoseconds since the Unix epoch
 *        8     1  log_level   enum kernel_log_level
 *        9     3  (padding inserted by the compiler; contents undefined)
 *       12     4  error_code  a positive Linux errno value, 0 when there is no error
 *       16     4  flow_id     groups the events of one operation
 *       20   108  message     text, NUL-padded; not necessarily NUL-terminated
 *                             when it fills the whole array
 */
#ifndef KERNEL_LOG_H
#define KERNEL_LOG_H

#include <stddef.h>
#include <stdint.h>

#define KERNEL_LOG_RECORD_SIZE 128
#define KERNEL_LOG_MESSAGE_LEN 108

enum kernel_log_level {
    KERNEL_LOG_DEBUG = 0,
    KERNEL_LOG_INFO = 1,
    KERNEL_LOG_WARN = 2,
    KERNEL_LOG_ERROR = 3,
    KERNEL_LOG_CRITICAL = 4,
};

struct kernel_log {
    uint64_t timestamp;
    uint8_t log_level;
    int32_t error_code;
    uint32_t flow_id;
    char message[KERNEL_LOG_MESSAGE_LEN];
};

/* The layout is a contract with the agent's decoder: fail the build if it drifts. */
_Static_assert(sizeof(struct kernel_log) == KERNEL_LOG_RECORD_SIZE, "kernel_log must be 128 bytes");
_Static_assert(offsetof(struct kernel_log, timestamp) == 0, "timestamp offset");
_Static_assert(offsetof(struct kernel_log, log_level) == 8, "log_level offset");
_Static_assert(offsetof(struct kernel_log, error_code) == 12, "error_code offset");
_Static_assert(offsetof(struct kernel_log, flow_id) == 16, "flow_id offset");
_Static_assert(offsetof(struct kernel_log, message) == 20, "message offset");

#if defined(__BYTE_ORDER__) && __BYTE_ORDER__ != __ORDER_LITTLE_ENDIAN__
#error "kernel_log records are little-endian; this platform is not"
#endif

#endif /* KERNEL_LOG_H */
