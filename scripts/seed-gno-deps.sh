#!/usr/bin/env bash
# Copies the realm's dependencies (and theirs) from a local gno checkout
# into realm/.deps (gitignored) so gno test resolves them from the workspace
# instead of querying a live chain.
# Usage: GNOROOT=/path/to/gno scripts/seed-gno-deps.sh
set -euo pipefail
: "${GNOROOT:?set GNOROOT to a gnolang/gno checkout}"
cache="$(cd "$(dirname "$0")/.." && pwd)/realm/.deps"
# The token test realm (realm/r/speakeasytest/pooltoken) uses the GRC20
# registry and the foo20 demo token.
todo=(gno.land/p/nt/avl/v0 gno.land/p/nt/testutils/v0 gno.land/r/nt/grc20reg/v0 gno.land/r/demo/defi/foo20)
seen=" " # bash 3.2 (macOS) has no associative arrays
while ((${#todo[@]})); do
  pkg="${todo[0]}"; todo=("${todo[@]:1}")
  [[ "$seen" == *" $pkg "* ]] && continue
  seen="$seen$pkg "
  src="$GNOROOT/examples/$pkg"
  [[ -d "$src" ]] || { echo "missing $src" >&2; exit 1; }
  mkdir -p "$cache/$pkg"
  cp "$src"/*.gno "$src"/gnomod.toml "$cache/$pkg/" 2>/dev/null || true
  # Imports only (not strings in comments), of non-test files.
  for dep in $(for f in "$src"/*.gno; do [[ "$f" == *_test.gno ]] || sed -n '/^import (/,/^)/p; /^import "/p' "$f"; done \
      | grep -o '"gno.land/[pr]/[a-z0-9_/]*"' | tr -d '"' | sort -u); do
    todo+=("$dep")
  done
done
echo "seeded $(wc -w <<<"$seen" | tr -d ' ') packages into $cache"
