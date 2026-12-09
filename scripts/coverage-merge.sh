#!/usr/bin/env bash
# Merges the Go, web and C LCOV reports into coverage/all.lcov, writes the
# HTML report to coverage/index.html and the total line coverage to
# coverage/total.txt. Run by `make coverage` inside the C test image (lcov),
# from the repository root.
set -euo pipefail

out=coverage
parts=$out/parts

# Start from a clean report, so pages for deleted sources don't linger. Keep
# the floor and the Go inputs written just before this script runs.
find "$out" -mindepth 1 -maxdepth 1 ! -name floor.txt ! -name go.out ! -name go.lcov -exec rm -rf {} +
mkdir -p "$parts"

# Paths relative to the repository root, so genhtml finds the sources.
cp coverage/go.lcov "$parts/go.lcov"
sed 's|^SF:|SF:web/|' web/coverage/lcov.info > "$parts/web.lcov"
sed "s|^SF:$PWD/|SF:|" kernel/build/Linux/coverage.lcov > "$parts/c.lcov"

# What the coverage goal does not cover: entry-point wiring, shared test
# helpers, end-to-end test tools, the vendored UI kit and generated code.
exclude=(
  'cmd/*'
  'web/app/layout.tsx'
  'web/components/ui/*'
  'agent/kernelabi/internal/gen/*'
  'internal/testutil/*'
  'tests/*'
  '*/layout_gen.go'
  'web/lib/types.ts'
)

args=()
for f in "$parts"/*.lcov; do
  [ -s "$f" ] && args+=(--add-tracefile "$f")
done
ignore=(--ignore-errors inconsistent,inconsistent,unused,unused,empty,format,source,category,category)
lcov --quiet "${args[@]}" --output-file "$out/merged.lcov" "${ignore[@]}"
lcov --quiet --remove "$out/merged.lcov" "${exclude[@]}" --output-file "$out/all.lcov" "${ignore[@]}"
rm -f "$out/merged.lcov"

genhtml --quiet --title "Drone telemetry coverage" --output-directory "$out" "$out/all.lcov" "${ignore[@]}" >/dev/null

# "lines......: 87.5% (35 of 40 lines)"
summary=$(lcov --summary "$out/all.lcov" "${ignore[@]}" 2>&1 | grep -E '^ *lines')
percent=$(echo "$summary" | sed -E 's/.*: ([0-9.]+)%.*/\1/')
detail=$(echo "$summary" | sed -E 's/.*\((.*)\).*/\1/')
echo "$percent" > "$out/total.txt"
echo "Total line coverage: $percent% ($detail). Report: coverage/index.html"
