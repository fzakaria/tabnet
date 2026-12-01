# `nix run .#dev`: the whole network on this machine, at
# http://localhost:8080, with the door that believes any name. Its state
# goes in ./data.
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
