#!/bin/sh
# Build the node for the browser into web/, for a checkout: `go build
# ./cmd/tabnet` then embeds it. `nix build` does the same in its own
# tree (nix/node.nix) and does not use this script.
set -eu

cd "$(dirname "$0")/.."

# ts_omit_logtail: no log of the node is sent to Tailscale.
GOOS=js GOARCH=wasm go build -tags ts_omit_logtail -ldflags "-s -w" -o web/node.wasm ./cmd/node
gzip -9 -f web/node.wasm

# Go's loader has to be the one of the compiler that built the node.
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" web/wasm_exec.js
chmod u+w web/wasm_exec.js
