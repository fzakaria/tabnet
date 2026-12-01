# `nix run .#dev`: run tabnet locally on http://localhost:8080 with the dev door
# and state stored in ./data.
{
  pkgs,
  tabnet,
}:
pkgs.writeShellApplication {
  name = "tabnet-dev";
  text = ''
    exec ${pkgs.lib.getExe tabnet} \
      --headscale ${pkgs.lib.getExe pkgs.headscale} \
      --door dev \
      "$@"
  '';
}
