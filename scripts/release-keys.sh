#!/usr/bin/env bash
# Prepares the ceremony release: writes keys/ceremony/SHA256SUMS (commit it)
# and packs the transcript into dist/ceremony-transcript.tar.gz. It uploads
# nothing; it prints the gh command that publishes the release.
#
# Usage: scripts/release-keys.sh <ceremony directory>
set -euo pipefail
cd "$(dirname "$0")/.."

src=${1:?usage: scripts/release-keys.sh <ceremony directory>}
dir=keys/ceremony
release=$(sed -n 's/^RELEASE=//p' scripts/fetch-keys.sh)

files=()
for c in insert transact withdraw; do
  for ext in r1cs pk vk; do
    [[ -f $dir/$c.$ext ]] || { echo "missing $dir/$c.$ext" >&2; exit 1; }
    files+=("$c.$ext")
  done
done
if command -v sha256sum >/dev/null; then sum=(sha256sum); else sum=(shasum -a 256); fi
(cd "$dir" && "${sum[@]}" "${files[@]}") >"$dir/SHA256SUMS"

mkdir -p dist
tar -czf dist/ceremony-transcript.tar.gz -C "$(dirname "$src")" "$(basename "$src")"
(cd dist && "${sum[@]}" ceremony-transcript.tar.gz)

echo "wrote $dir/SHA256SUMS. To publish (after committing it):"
echo "  gh release create $release --title 'Setup ceremony 2026-12-02' \\"
echo "    ${files[*]/#/$dir/} dist/ceremony-transcript.tar.gz"
