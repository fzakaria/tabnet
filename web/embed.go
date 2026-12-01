// Package web embeds the static web UI and compiled WebAssembly node.
package web

import "embed"

// Files holds the web UI assets plus build artifacts (node.wasm.gz and
// wasm_exec.js) populated by `nix build` or tools/build-node.sh.
//
//go:embed *
var Files embed.FS
