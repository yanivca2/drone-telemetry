#!/usr/bin/env bash
# Runs commands side by side and reports each one's output as a block, in the
# order given, so the logs stay readable (make 3.81 on macOS has no
# --output-sync). Fails if any command fails, after all have finished.
#
# Usage: scripts/parallel.sh 'name::command' ...
set -uo pipefail

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

names=() pids=() starts=()
for job in "$@"; do
  name=${job%%::*} cmd=${job#*::}
  [ "$name" != "$job" ] || {
    echo "parallel: '$job' is not name::command" >&2
    exit 2
  }
  names+=("$name")
  starts+=("$SECONDS")
  bash -c "$cmd" >"$tmp/${#names[@]}.log" 2>&1 &
  pids+=($!)
  echo "parallel: started $name"
done

failed=()
for i in "${!names[@]}"; do
  wait "${pids[$i]}"
  status=$?
  echo
  echo "===== ${names[$i]} (exit $status) ====="
  cat "$tmp/$((i + 1)).log"
  [ "$status" -eq 0 ] || failed+=("${names[$i]}")
done

echo
if [ "${#failed[@]}" -gt 0 ]; then
  echo "parallel: FAILED: ${failed[*]}" >&2
  exit 1
fi
echo "parallel: all passed (${names[*]}) in $((SECONDS - starts[0]))s"
