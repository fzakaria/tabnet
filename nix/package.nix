# The gate (cmd/tabnet) as one static file: the page, its scripts and
# the node are embedded, and the binary links against nothing, so the
# file runs on whatever Linux the network's machine has.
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

  # The node goes where the gate embeds the site from.
  preBuild = ''
    cp ${node}/node.wasm.gz ${node}/wasm_exec.js web/
  '';

  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X main.version=${go.version}"

    # The build's own path in the store, which the page shows at its
    # foot.
    "-X main.build=${placeholder "out"}"
  ];

  # The tests that join real nodes to a real network need headscale.
  nativeCheckInputs = [ pkgs.headscale ];

  # Every package's tests, not only the command's.
  checkPhase = ''
    runHook preCheck
    go test ./...
    runHook postCheck
  '';

  meta = {
    description = "A private network whose members are browser tabs";
    homepage = "https://github.com/fzakaria/tabnet";
    license = lib.licenses.mit;
    mainProgram = "tabnet";
    platforms = lib.platforms.linux;
  };
}
