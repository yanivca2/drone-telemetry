# Linux toolchain for the C tests and the coverage merge: gcc with
# AddressSanitizer and UBSan, make, and lcov (geninfo, genhtml).
FROM debian:13-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends gcc libc6-dev make lcov \
 && rm -rf /var/lib/apt/lists/*
