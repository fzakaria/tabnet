#!/bin/sh
# Build the WebAssembly node into web/ for non-Nix builds (`go build ./cmd/tabnet`).
# Nix builds use nix/node.nix instead.
set -eu

cd "$(dirname "$0")/.."

# ts_omit_logtail disables Tailscale logtail uploads and log file creation.
GOOS=js GOARCH=wasm go build -tags ts_omit_logtail -ldflags "-s -w" -o web/node.wasm ./cmd/node
gzip -9 -f web/node.wasm

# Copy wasm_exec.js from the same Go toolchain that compiled node.wasm.
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" web/wasm_exec.js
chmod u+w web/wasm_exec.js
