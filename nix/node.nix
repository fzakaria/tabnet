# Build cmd/node for WebAssembly (node.wasm.gz + matching wasm_exec.js).
# tools/build-node.sh performs the same build for non-Nix checkouts.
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

  # Cross-compile to js/wasm with logtail omitted.
  buildPhase = ''
    runHook preBuild
    GOOS=js GOARCH=wasm go build \
      -tags ts_omit_logtail \
      -ldflags "-s -w" \
      -o node.wasm ./cmd/node
    runHook postBuild
  '';

  # Core node logic lives in internal/node and is tested in the tabnet package.
  doCheck = false;

  installPhase = ''
    runHook preInstall
    mkdir -p $out
    gzip -9 -n -c node.wasm > $out/node.wasm.gz
    cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" $out/wasm_exec.js
    runHook postInstall
  '';

  meta = {
    description = "WebAssembly Tailscale node for tabnet";
    homepage = "https://github.com/fzakaria/tabnet";
    license = lib.licenses.mit;
  };
}
