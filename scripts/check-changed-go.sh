#!/usr/bin/env bash
# scripts/check-changed-go.sh
#
# Pre-commit helper (Phase 18, 7.69): gofmt-check the staged Go files and
# run `go vet` on the packages containing them. Invoked by
# .pre-commit-config.yaml with the staged .go file list as arguments;
# with no arguments it checks all staged .go files.
set -euo pipefail

if [ "$#" -gt 0 ]; then
    files=("$@")
else
    mapfile -t files < <(git diff --cached --name-only --diff-filter=ACM -- '*.go' || true)
fi

if [ "${#files[@]}" -eq 0 ]; then
    echo "check-changed-go: no staged Go files"
    exit 0
fi

unformatted="$(gofmt -l "${files[@]}")"
if [ -n "${unformatted}" ]; then
    echo "ERROR: the following staged Go files are not gofmt-formatted:" >&2
    echo "${unformatted}" >&2
    echo "Run: gofmt -w <file>" >&2
    exit 1
fi

# Deduplicate package directories (strip the file name, keep ./pkg/... form).
declare -A pkgs=()
for f in "${files[@]}"; do
    dir="$(dirname "${f}")"
    [ "${dir}" = "." ] && dir="."
    pkgs["./${dir}"]=1
done

for pkg in "${!pkgs[@]}"; do
    echo "go vet ${pkg}"
    go vet "${pkg}"
done
