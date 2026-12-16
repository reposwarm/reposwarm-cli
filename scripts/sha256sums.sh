#!/bin/sh
# Write <dir>/SHA256SUMS covering every reposwarm-* binary in <dir>, then
# check it. Used by .github/workflows/release.yml; run it locally the same way:
#   sh scripts/sha256sums.sh dist
set -eu

DIR="${1:?usage: sha256sums.sh <dist-dir>}"
cd "$DIR"

set -- reposwarm-*
if [ ! -f "$1" ]; then
  echo "sha256sums: no reposwarm-* binaries in $DIR" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  sum() { sha256sum "$@"; }
else
  sum() { shasum -a 256 "$@"; }
fi

# Sorted names, "<hash>  <name>" lines: the format sha256sum -c reads.
sum "$@" > SHA256SUMS.tmp
LC_ALL=C sort -k2 SHA256SUMS.tmp > SHA256SUMS
rm -f SHA256SUMS.tmp

# Every binary must have exactly one line, and every line must check out.
for f in "$@"; do
  n=$(awk -v f="$f" '$2 == f' SHA256SUMS | wc -l)
  [ "$n" -eq 1 ] || { echo "sha256sums: $f has $n lines" >&2; exit 1; }
done
lines=$(wc -l < SHA256SUMS)
[ "$lines" -eq "$#" ] || { echo "sha256sums: $lines lines for $# binaries" >&2; exit 1; }
sum -c SHA256SUMS >/dev/null

cat SHA256SUMS
