#!/usr/bin/env bash
# Builds the contributor app for every common platform, with the
# coordinator URL built in, plus SHA256SUMS and one-line installers.
# Usage: COORDINATOR=https://ceremony.example VERSION=v1 \
#        BASE_URL=https://where.the.files.will.be/served scripts/ceremony-release.sh
# The builds are reproducible (same Go version, same inputs, same bytes),
# so anyone can rebuild and compare against SHA256SUMS.
set -euo pipefail
: "${COORDINATOR:?set COORDINATOR to the coordinator URL}"
: "${VERSION:?set VERSION, e.g. v1}"
: "${BASE_URL:?set BASE_URL to where the release files will be downloaded from}"
cd "$(dirname "$0")/.."
OUT=${OUT:-dist/ceremony-$VERSION}
rm -rf "$OUT"; mkdir -p "$OUT"
BASE_URL=${BASE_URL%/}
for t in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os=${t%/*}; arch=${t#*/}; ext=""; [[ $os == windows ]] && ext=.exe
  GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.coordinator=$COORDINATOR -X main.version=$VERSION" \
    -o "$OUT/speakeasy-ceremony-$os-$arch$ext" ./cmd/speakeasy-ceremony
done
sed -e "s|@BASE_URL@|$BASE_URL|g" -e "s|@VERSION@|$VERSION|g" scripts/ceremony-install.sh >"$OUT/install.sh"
sed -e "s|@BASE_URL@|$BASE_URL|g" -e "s|@VERSION@|$VERSION|g" scripts/ceremony-install.ps1 >"$OUT/install.ps1"
(cd "$OUT" && shasum -a 256 speakeasy-ceremony-* install.sh install.ps1 >SHA256SUMS)
echo "built $OUT for $COORDINATOR (go $(go env GOVERSION)):"
cat "$OUT/SHA256SUMS"
cat <<MSG

Upload everything in $OUT to $BASE_URL, then give contributors:
  macOS / Linux:  curl -fsSL $BASE_URL/install.sh | sh
  Windows:        irm $BASE_URL/install.ps1 | iex
MSG
