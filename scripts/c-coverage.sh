#!/usr/bin/env bash
# Writes LCOV line coverage for the given C sources from the gcov data in a
# build directory. Run by `make -C kernel coverage` inside the C test image.
#   c-coverage.sh BUILD_DIR OUTPUT.lcov [SOURCE.c ...]
set -euo pipefail

build=$1 out=$2
shift 2

if [ "$#" -eq 0 ]; then
  : > "$out" # no kernel sources yet: an empty report
  exit 0
fi

sources=()
for src in "$@"; do sources+=("$(cd "$(dirname "$src")" && pwd)/$(basename "$src")"); done

lcov --quiet --capture --directory "$build" --output-file "$out.all" --ignore-errors inconsistent,unused
lcov --quiet --extract "$out.all" "${sources[@]}" --output-file "$out" --ignore-errors unused
rm -f "$out.all"
