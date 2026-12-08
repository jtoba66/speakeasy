#!/usr/bin/env bash
# Downloads the ceremony's proving keys into keys/ceremony and checks each
# file against keys/ceremony/SHA256SUMS. Files already present and matching
# are kept. The keys are too large for git, so they ship as assets of a
# GitHub release; the verifying keys are committed and on chain.
#
# Usage: scripts/fetch-keys.sh
#   KEYS_URL  overrides where the files come from (default: this repo's
#             release named in RELEASE below).
set -euo pipefail
cd "$(dirname "$0")/.."

RELEASE=ceremony-2026-12-02
dir=keys/ceremony
sums=$dir/SHA256SUMS

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

if [[ -z "${KEYS_URL:-}" ]]; then
  repo=$(git remote get-url origin)
  repo=${repo%.git}
  repo=${repo#git@github.com:}
  repo=${repo#https://github.com/}
  KEYS_URL=https://github.com/$repo/releases/download/$RELEASE
fi

while read -r want name; do
  f=$dir/$name
  if [[ -f "$f" && "$(sha256 "$f")" == "$want" ]]; then
    continue
  fi
  echo "downloading $name"
  curl -fsSL --retry 3 -o "$f.part" "$KEYS_URL/$name"
  got=$(sha256 "$f.part")
  if [[ "$got" != "$want" ]]; then
    rm -f "$f.part"
    echo "$name: sha256 $got, want $want" >&2
    exit 1
  fi
  mv "$f.part" "$f"
done <"$sums"
echo "keys in $dir match SHA256SUMS"
