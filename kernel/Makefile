# Builds and tests the C side: the kernel header, the mock log generator
# (added in E1.2) and their tests. From the repository root, `make test` runs
# this inside a Linux container and `make test-unit` runs it natively.

CC      ?= cc
# -O0 keeps every source line separate, so coverage shows exactly which lines ran.
CFLAGS  := -std=c11 -Wall -Wextra -Wpedantic -Werror -g -O0

UNAME := $(shell uname -s)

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
# Kernel sources under test (none yet; E1.2 adds them).
LIB_SRCS   := $(filter-out mockgen.c,$(wildcard *.c))

RUNNER := $(BUILD)/test-runner

.PHONY: test coverage clean FORCE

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

# Line coverage of the kernel sources (not the tests) as LCOV, for the root
# `make coverage`. Needs lcov, which the test container provides.
coverage: test
	../scripts/c-coverage.sh $(BUILD) $(BUILD)/coverage.lcov $(LIB_SRCS)

clean:
	rm -rf build

FORCE:
