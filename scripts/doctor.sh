#!/usr/bin/env bash
# Checks that the development toolchain is installed and recent enough.
# Exits non-zero if a required tool is missing or too old; optional tools only warn.
set -u

failures=0
warnings=0

if [ -t 1 ]; then
  green=$'\033[32m'; red=$'\033[31m'; yellow=$'\033[33m'; reset=$'\033[0m'
else
  green=''; red=''; yellow=''; reset=''
fi

ok()   { printf '%s✔%s %-16s %s\n' "$green" "$reset" "$1" "$2"; }
bad()  { printf '%s✘%s %-16s %s\n' "$red" "$reset" "$1" "$2"; failures=$((failures + 1)); }
warn() { printf '%s!%s %-16s %s\n' "$yellow" "$reset" "$1" "$2"; warnings=$((warnings + 1)); }

# version_ge A B: true if dotted version A >= B.
version_ge() {
  [ "$(printf '%s\n%s\n' "$2" "$1" | sort -t. -k1,1n -k2,2n -k3,3n | head -n1)" = "$2" ]
}

# first_version TEXT: the first dotted number (x.y or x.y.z) in TEXT.
first_version() {
  printf '%s' "$1" | grep -Eo '[0-9]+\.[0-9]+(\.[0-9]+)?' | head -n1
}

# check NAME MIN HINT CMD...: run CMD, extract a version and compare it with MIN.
check() {
  name=$1 min=$2 hint=$3
  shift 3
  if ! command -v "$1" >/dev/null 2>&1; then
    bad "$name" "missing (install: $hint)"
    return
  fi
  if ! out=$("$@" 2>&1); then
    bad "$name" "'$*' failed: $(printf '%s' "$out" | head -n1)"
    return
  fi
  version=$(first_version "$out")
  if [ -z "$version" ]; then
    bad "$name" "could not read a version from '$*'"
  elif version_ge "$version" "$min"; then
    ok "$name" "$version"
  else
    bad "$name" "$version is older than $min (upgrade: $hint)"
  fi
}

echo "Required tools"
check go             1.24  "brew install go"                go version
check node           22.0  "brew install node"              node -v
check pnpm           9.0   "brew install pnpm"              pnpm -v
check cc             1.0   "xcode-select --install"         cc --version
check make           3.81  "xcode-select --install"         make --version
check git            2.30  "brew install git"               git --version
check jq             1.6   "brew install jq"                jq --version
check golangci-lint  2.0   "brew install golangci-lint"     golangci-lint --version
check "docker compose" 2.0 "brew install --cask orbstack"   docker compose version

echo
echo "Optional tools"
if command -v psql >/dev/null 2>&1; then
  ok psql "$(first_version "$(psql --version)")"
elif [ -x /opt/homebrew/opt/libpq/bin/psql ]; then
  warn psql "installed but not on PATH (add /opt/homebrew/opt/libpq/bin)"
else
  warn psql "missing (install: brew install libpq)"
fi
if command -v websocat >/dev/null 2>&1; then
  ok websocat "$(first_version "$(websocat --version)")"
else
  warn websocat "missing (install: brew install websocat)"
fi
if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  ok "docker engine" "running"
else
  warn "docker engine" "not running (start OrbStack or Docker Desktop before 'make up')"
fi

echo
if [ "$failures" -gt 0 ]; then
  echo "${red}$failures required tool(s) missing or too old.${reset}"
  exit 1
fi
echo "${green}All required tools are installed${reset} ($warnings warning(s))."
