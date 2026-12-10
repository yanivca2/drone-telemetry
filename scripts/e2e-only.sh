#!/usr/bin/env bash
# Runs only the named end-to-end drills and browser specs against the stack
# that is already up (make up); `make e2e-only` calls it. It never runs
# `make up` itself, and tells smoke.sh not to either.
#
#   DRILLS  tests/e2e/<name>.sh scripts, in the order given ("presence control")
#   SPECS   web/e2e/<name>.spec.ts or web/e2e/<name>.drill.spec.ts files ("fleet home")
#   COMPOSE, QUICK  passed to every drill, as make e2e and make e2e-quick do
#   WEB     the web directory (default web)
#
# No DRILLS runs no drills; no SPECS runs no browser tests. Every name is
# checked before anything runs, and an unknown one fails with the known names.
# Regular specs run in Playwright's chromium project, then drill specs (which
# break part of the stack on purpose) in its drills project, one at a time.
# The browser log storm runs 120 s, or 30 s with QUICK=1, as in make e2e and
# make e2e-quick.
set -euo pipefail
# Arrays are expanded as ${a[@]+"${a[@]}"}: bash 3.2 (macOS) calls an empty one unbound.
cd "$(dirname "$0")/.."

web=${WEB:-web}
read -r -a drills <<<"${DRILLS:-}"
read -r -a specs <<<"${SPECS:-}"

known_drills() { (cd tests/e2e && ls -- *.sh) | sed 's/\.sh$//' | tr '\n' ' '; }
known_specs() { (cd "$web/e2e" && ls -- *.spec.ts) | sed -E 's/(\.drill)?\.spec\.ts$//' | tr '\n' ' '; }

fail=0
drill_files=()
for name in ${drills[@]+"${drills[@]}"}; do
  if [[ "$name" =~ ^[A-Za-z0-9_-]+$ && -f "tests/e2e/$name.sh" ]]; then
    drill_files+=("tests/e2e/$name.sh")
  else
    echo "e2e-only: unknown drill '$name'; known drills: $(known_drills)" >&2
    fail=1
  fi
done
regular=()
drill_specs=()
for name in ${specs[@]+"${specs[@]}"}; do
  if [[ ! "$name" =~ ^[A-Za-z0-9_-]+$ ]]; then
    : # not a file name: reported below
  elif [ -f "$web/e2e/$name.spec.ts" ]; then
    regular+=("e2e/$name.spec.ts")
    continue
  elif [ -f "$web/e2e/$name.drill.spec.ts" ]; then
    drill_specs+=("e2e/$name.drill.spec.ts")
    continue
  fi
  echo "e2e-only: unknown spec '$name'; known specs: $(known_specs)" >&2
  fail=1
done
[ "$fail" -eq 0 ] || exit 2
if [ "${#drill_files[@]}" -eq 0 ] && [ "${#regular[@]}" -eq 0 ] && [ "${#drill_specs[@]}" -eq 0 ]; then
  echo "e2e-only: nothing to run; name some with DRILLS=\"...\" and/or SPECS=\"...\"" >&2
  exit 2
fi

for script in ${drill_files[@]+"${drill_files[@]}"}; do
  echo "e2e-only: $script"
  COMPOSE="${COMPOSE:-}" QUICK="${QUICK:-}" E2E_NO_UP=1 "$script"
done

if [ "${#regular[@]}" -gt 0 ] || [ "${#drill_specs[@]}" -gt 0 ]; then
  pnpm --dir "$web" exec playwright install chromium
  export STORM_SECONDS=${STORM_SECONDS:-$([ -n "${QUICK:-}" ] && echo 30 || echo 120)}
  export QUIET_SAMPLES=${QUIET_SAMPLES:-3}
  if [ "${#regular[@]}" -gt 0 ]; then
    echo "e2e-only: browser specs: ${regular[*]}"
    pnpm --dir "$web" exec playwright test --project=chromium ${regular[@]+"${regular[@]}"}
  fi
  if [ "${#drill_specs[@]}" -gt 0 ]; then
    echo "e2e-only: browser drills: ${drill_specs[*]}"
    pnpm --dir "$web" exec playwright test --project=drills --no-deps ${drill_specs[@]+"${drill_specs[@]}"}
  fi
fi
echo "e2e-only: OK"
