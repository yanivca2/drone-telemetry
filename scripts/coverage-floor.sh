#!/usr/bin/env bash
# Fails if the total line coverage (coverage/total.txt, written by
# `make coverage`) is below the floor in coverage/floor.txt.
#
# The floor only ever goes up: raise it in the same commit when coverage
# improves. With BASE_REF set (CI sets it to the commit being built on), this
# also fails if coverage/floor.txt is lower than it was at BASE_REF.
set -euo pipefail

total=$(cat coverage/total.txt)
floor=$(grep -Eo '^[0-9.]+' coverage/floor.txt)

below() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a + 0 < b + 0) }'; }

if [ -n "${BASE_REF:-}" ]; then
  if base=$(git show "$BASE_REF:coverage/floor.txt" 2>/dev/null | grep -Eo '^[0-9.]+'); then
    if below "$floor" "$base"; then
      echo "coverage/floor.txt was lowered from $base% to $floor%; the floor only goes up." >&2
      exit 1
    fi
  else
    echo "No coverage floor at $BASE_REF to compare with; skipping the floor-lowered check."
  fi
fi

if below "$total" "$floor"; then
  echo "Coverage $total% is below the floor of $floor% (coverage/floor.txt)." >&2
  exit 1
fi
echo "Coverage $total% meets the floor of $floor%."
