# The node (cmd/node) for the browser: Tailscale's client compiled to
# WebAssembly, compressed, beside the loader of the Go that compiled it.
#
# tools/build-node.sh makes the same two files for a checkout.
{ pkgs }:
let
  go = import ./go.nix;
  lib = pkgs.lib;
in
pkgs.buildGoModule {
  pname = "tabnet-node";
  inherit (go) version vendorHash;

  src = import ./source.nix { inherit lib; };

  env.CGO_ENABLED = 0;

  # buildGoModule builds for the machine it runs on, so the build for the
  # browser is spelled out. ts_omit_logtail keeps the node from sending
  # its log to Tailscale.
  buildPhase = ''
    runHook preBuild
    GOOS=js GOARCH=wasm go build \
      -tags ts_omit_logtail \
      -ldflags "-s -w" \
      -o node.wasm ./cmd/node
    runHook postBuild
  '';

  # There is nothing to run: the node's logic is internal/node, whose
  # tests the gate's package runs.
  doCheck = false;

  installPhase = ''
    runHook preInstall
    mkdir -p $out
    gzip -9 -n -c node.wasm > $out/node.wasm.gz
    cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" $out/wasm_exec.js
    runHook postInstall
  '';

  meta = {
    description = "A tabnet node for the browser: Tailscale's client as WebAssembly";
    homepage = "https://github.com/fzakaria/tabnet";
    license = lib.licenses.mit;
  };
}
