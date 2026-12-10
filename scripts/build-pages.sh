#!/usr/bin/env bash
# Builds the app as static files for Cloudflare Pages (or any static
# host), configured for the onyx vault, with the same settings
# scripts/serve-onyx.sh serves. The relayer still runs on a server.
# Usage: VAULT=gno.land/r/<addr>/speakeasy/v0 RELAYER_URL=https://<relayer> scripts/build-pages.sh
# Then:  npx wrangler pages deploy dist/pages --project-name speakeasy
set -euo pipefail
cd "$(dirname "$0")/.."
: "${VAULT:?set VAULT to the deployed vault realm path}"
: "${RELAYER_URL:?set RELAYER_URL to the public https URL of the relayer}"
CHAIN=onyx-1
# Nodes in failover order: the official RPC, then a community one.
RPC=https://rpc.onyx.testnets.gno.land:443,https://rpc.onyx-1.gno.aviaone.com
OUT=${OUT:-dist/pages}
KEYS=${SPEAKEASY_KEYS:-keys/ceremony}
[[ -f $KEYS/transact.pk ]] || { echo "$KEYS has no proving keys: run make keys (they must be the ones the vault was deployed with)" >&2; exit 1; }
make web >/dev/null
rm -rf "$OUT"
CGO_ENABLED=0 go run ./cmd/speakeasy web -export "$OUT" -keys "$KEYS" \
  -vault "$VAULT" -vault-relayer-url "$RELAYER_URL" -remote "$RPC" -chainid "$CHAIN" -tor off \
  -chain-name "Gno.land onyx" \
  -explorer "https://gnoscan.io/transactions/details?txhash={hash}&chainId=$CHAIN" \
  -gnoweb "https://onyx.testnets.gno.land/${VAULT#gno.land/}"
du -sh "$OUT"
echo "deploy with: npx wrangler pages deploy $OUT --project-name speakeasy"
