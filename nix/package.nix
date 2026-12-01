# Static tabnet server binary with embedded web assets and node.wasm.gz.
{ pkgs, node }:
let
  go = import ./go.nix;
  lib = pkgs.lib;
in
pkgs.buildGoModule {
  pname = "tabnet";
  inherit (go) version vendorHash;

  src = import ./source.nix { inherit lib; };
  subPackages = [ "cmd/tabnet" ];

  # Stage compiled Wasm assets into web/ for go:embed.
  preBuild = ''
    cp ${node}/node.wasm.gz ${node}/wasm_exec.js web/
  '';

  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X main.version=${go.version}"
    "-X main.build=${placeholder "out"}"
  ];

  # Integration tests launch a real headscale process.
  nativeCheckInputs = [ pkgs.headscale ];

  # Run tests across all packages, not just subPackages.
  checkPhase = ''
    runHook preCheck
    go test ./...
    runHook postCheck
  '';

  meta = {
    description = "A private network of browser tabs";
    homepage = "https://github.com/fzakaria/tabnet";
    license = lib.licenses.mit;
    mainProgram = "tabnet";
    platforms = lib.platforms.linux;
  };
}
