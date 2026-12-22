#!/usr/bin/env bash
# scripts/run-fuzz.sh [fuzztime]   (default: 20s per target)
#
# Runs every native Go fuzz target in the repo for a bounded time, failing
# on the first crash. Seeds live in each package's testdata/fuzz/<Target>/
# and are committed, so a plain `go test` also replays them. Used by the
# Forgejo validate-and-test job (Phase 18, 7.69).
set -euo pipefail

FUZZTIME="${1:-20s}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
cd "${REPO_ROOT}"

declare -A seen=()
targets=()
while IFS= read -r line; do
    file="${line%%:*}"
    name="$(printf '%s' "${line}" | sed -nE 's/^.*func (Fuzz[A-Za-z0-9_]+)\(.*/\1/p')"
    [ -n "${name}" ] || continue
    key="${file}|${name}"
    if [ -n "${seen[${key}]:-}" ]; then
        continue
    fi
    seen["${key}"]=1
    targets+=("$(dirname "${file}")|${name}")
done < <(grep -rnE --include='*_test.go' '^func Fuzz[A-Za-z0-9_]+\(' . || true)

if [ "${#targets[@]}" -eq 0 ]; then
    echo "ERROR: no fuzz targets found; refusing to report a green fuzz run" >&2
    exit 1
fi

for entry in "${targets[@]}"; do
    pkg_dir="${entry%%|*}"
    name="${entry##*|}"
    echo "=== fuzz ${name} in ${pkg_dir} (${FUZZTIME}) ==="
    go test -run='^$' -fuzz="^${name}$" -fuzztime="${FUZZTIME}" "./${pkg_dir}/"
done

echo "All ${#targets[@]} fuzz targets completed without a crash."
