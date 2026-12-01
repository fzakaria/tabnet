// Package web holds the site's files: the page, its scripts, and the
// node built for the browser.
package web

import "embed"

// Files are the page, its styles and its scripts. The node
// (node.wasm.gz) and Go's loader for it (wasm_exec.js) are build
// products that sit in this directory too, when they have been built:
// `nix build` puts them here, and tools/build-node.sh does for a
// checkout.
//
//go:embed *
var Files embed.FS
