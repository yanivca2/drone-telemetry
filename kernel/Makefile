# Builds and tests the C side: the kernel header (kernel_log.h), the mock
# generator (mockgen) and their tests.
#
#   make            build build/<OS>/mockgen
#   make test       build and run the tests (with sanitizers and coverage)
#   make golden     regenerate the golden records in testdata/
#
# From the repository root, `make test` runs the tests inside a Linux container
# and `make test-unit` runs them natively.

CC      ?= cc
# -O0 keeps every source line separate, so coverage shows exactly which lines ran.
# -ffp-contract=off keeps floating-point results identical across compilers
# (no fused multiply-add), so golden records match on every platform.
CFLAGS  := -std=c11 -Wall -Wextra -Wpedantic -Werror -ffp-contract=off -g -O0

UNAME := $(shell uname -s)

# The generator itself is built optimised, without sanitizers or coverage.
MOCKGEN_CFLAGS := -std=c11 -Wall -Wextra -Wpedantic -Werror -ffp-contract=off -O2

# Tests run with AddressSanitizer and UBSan, and any finding fails the run.
# Apple clang's AddressSanitizer hangs at start-up on macOS 27, so native macOS
# builds use UBSan only; set SANITIZE_ASAN=1 to force AddressSanitizer anyway.
ifeq ($(UNAME)$(SANITIZE_ASAN),Darwin)
  SANITIZERS := undefined
else
  SANITIZERS := address,undefined
endif
SANITIZE := -fsanitize=$(SANITIZERS) -fno-omit-frame-pointer -fno-sanitize-recover=all
COVERAGE := --coverage

# Separate build directories keep macOS and Linux objects apart.
BUILD      := build/$(UNAME)
TEST_SRCS  := $(wildcard tests/*.c)
# Kernel sources under test: every .c file except the generator's main.
LIB_SRCS   := $(filter-out mockgen.c,$(wildcard *.c))

RUNNER  := $(BUILD)/test-runner
MOCKGEN := $(BUILD)/mockgen

.PHONY: all test coverage golden clean FORCE

all: $(MOCKGEN)

$(MOCKGEN): mockgen.c $(LIB_SRCS) $(wildcard *.h) | $(BUILD)
	$(CC) $(MOCKGEN_CFLAGS) -o $@ mockgen.c $(LIB_SRCS)

test: $(RUNNER)
	@echo "C tests with -fsanitize=$(SANITIZERS)"
	@rm -f $(BUILD)/*.gcda
	UBSAN_OPTIONS=print_stacktrace=1 ./$(RUNNER)

# Always rebuilt (it takes well under a second), so added, removed or replaced
# test files can never leave a stale runner behind.
$(RUNNER): FORCE | $(BUILD)
	$(CC) $(CFLAGS) $(SANITIZE) $(COVERAGE) -I. -Itests -o $@ $(TEST_SRCS) $(LIB_SRCS)

$(BUILD):
	mkdir -p $@

# Golden records for the agent's decoder tests: GOLDEN_N records from seed
# GOLDEN_SEED plus the edge records, and the JSON they must decode to. The
# output depends only on these and the sources, so rerunning it changes
# nothing unless the generator did; tests/kernel checks that by running this
# target with GOLDEN_OUT set to a temporary directory. The files are written
# to temporary names first, so a failed run leaves the old ones intact.
GOLDEN_N    := 200
GOLDEN_SEED := 42
GOLDEN_OUT  := testdata
golden: $(MOCKGEN)
	mkdir -p $(GOLDEN_OUT)
	./$(MOCKGEN) --golden $(GOLDEN_N) --seed $(GOLDEN_SEED) $(GOLDEN_OUT)/records.bin.tmp > $(GOLDEN_OUT)/records.json.tmp
	mv $(GOLDEN_OUT)/records.bin.tmp $(GOLDEN_OUT)/records.bin
	mv $(GOLDEN_OUT)/records.json.tmp $(GOLDEN_OUT)/records.json

# Line coverage of the kernel sources (not the tests) as LCOV, for the root
# `make coverage`. Needs lcov, which the test container provides.
coverage: test
	../scripts/c-coverage.sh $(BUILD) $(BUILD)/coverage.lcov $(LIB_SRCS)

clean:
	rm -rf build

FORCE:
