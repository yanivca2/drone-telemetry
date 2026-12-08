/*
 * Test helper: writes one struct kernel_log to stdout, built from the real
 * header, so the Go decoder is checked against the C compiler's layout.
 *
 *   write_record <timestamp_ns> <level> <error_code> <flow_id> <message|--fill>
 *
 * --fill fills the whole message array with 'x' (no terminating NUL). The
 * padding bytes are set to 0xAB, so a decoder that reads them would notice.
 */
#define _POSIX_C_SOURCE 200809L /* strnlen */

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "kernel_log.h"

int main(int argc, char **argv) {
    if (argc != 6) {
        fprintf(stderr, "usage: write_record <timestamp_ns> <level> <error_code> <flow_id> <message|--fill>\n");
        return 2;
    }
    struct kernel_log rec;
    memset(&rec, 0xAB, sizeof(rec));
    rec.timestamp = strtoull(argv[1], NULL, 10);
    rec.log_level = (uint8_t)strtoul(argv[2], NULL, 10);
    rec.error_code = (int32_t)strtol(argv[3], NULL, 10);
    rec.flow_id = (uint32_t)strtoul(argv[4], NULL, 10);
    memset(rec.message, 0, sizeof(rec.message));
    if (strcmp(argv[5], "--fill") == 0) {
        memset(rec.message, 'x', sizeof(rec.message));
    } else {
        memcpy(rec.message, argv[5], strnlen(argv[5], sizeof(rec.message)));
    }
    return fwrite(&rec, sizeof(rec), 1, stdout) == 1 ? 0 : 1;
}
