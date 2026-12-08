GNOROOT ?= $(HOME)/gnolang/gno
GNO     ?= gno

.PHONY: test test-go test-realm keys setup vectors deps web e2e e2e-web

test: test-go test-realm

test-go:
	go test ./...

deps:
	GNOROOT=$(GNOROOT) scripts/seed-gno-deps.sh

test-realm: deps
	cd realm && GNOROOT=$(GNOROOT) $(GNO) test ./r/...

# The ceremony's proving keys, downloaded from the GitHub release and
# checked against keys/ceremony/SHA256SUMS.
keys:
	scripts/fetch-keys.sh

# Throwaway single-party keys for test chains, written to keys/dev, and
# vk.gno rewritten to match (the committed vk.gno holds the ceremony keys:
# restore it with git before deploying). Use with SPEAKEASY_KEYS=keys/dev.
setup:
	go run ./cmd/speakeasy setup

vectors:
	go run ./cmd/speakeasy testvectors

# Builds the WASM prover the web app loads.
web:
	GOOS=js GOARCH=wasm go build -trimpath -buildvcs=false -o web/speakeasy.wasm ./cmd/wasm
	cp "$$(go env GOROOT)/lib/wasm/wasm_exec.js" web/

# Full flow on a local gnodev chain (needs gnodev and gnokey on PATH).
e2e:
	GNOROOT=$(GNOROOT) scripts/e2e.sh

# Same, driven through the web app in headless Chromium.
e2e-web:
	GNOROOT=$(GNOROOT) scripts/e2e-web.sh

# The whitepaper: docs/paper/paper.md -> speakeasy.pdf (needs pip install markdown pillow, and tests/web/node_modules).
paper:
	python3 docs/paper/build.py
	node docs/paper/pdf.mjs
