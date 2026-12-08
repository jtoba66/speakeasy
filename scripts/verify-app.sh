#!/usr/bin/env bash
# Checks that a hosted copy of the app serves exactly the files of a build.
# Each file the site serves is downloaded and compared with SHA256SUMS:
# the one attached to the release, or one from your own build
# (scripts/build-pages.sh writes dist/pages/SHA256SUMS).
#
# Usage: scripts/verify-app.sh <app URL> <SHA256SUMS>
set -euo pipefail
url=${1:?usage: scripts/verify-app.sh <app URL> <SHA256SUMS>}
sums=${2:?usage: scripts/verify-app.sh <app URL> <SHA256SUMS>}
url=${url%/}
[[ -s $sums ]] || { echo "$sums: no such file" >&2; exit 1; }
if command -v sha256sum >/dev/null; then sha() { sha256sum | cut -d' ' -f1; }; else sha() { shasum -a 256 | cut -d' ' -f1; }; fi

bad=0 n=0
while read -r want name; do
  # The host reads _headers itself and does not serve it.
  [[ $name == _headers ]] && continue
  n=$((n + 1))
  got=$(curl -fsSL --retry 2 "$url/$name" | sha) || got="(not served)"
  if [[ $got != "$want" ]]; then
    echo "DIFFERS  $name"
    bad=$((bad + 1))
  fi
done <"$sums"
if [[ $bad -gt 0 ]]; then
  echo "$bad of $n files differ from $sums"
  exit 1
fi
echo "all $n files served by $url match $sums"
