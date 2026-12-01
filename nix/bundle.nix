# Everything the network's machine needs, as one directory to copy
# over: the gate, headscale, and the deployment's own files.
{
  pkgs,
  tabnet,
  headscale,
}:
pkgs.runCommand "tabnet-bundle-${tabnet.version}" { } ''
  mkdir -p $out/bin $out/licenses
  cp ${tabnet}/bin/tabnet $out/bin/
  cp ${headscale}/bin/headscale $out/bin/

  # headscale is BSD-licensed, and so is the Tailscale code inside the
  # gate and the node.
  cp ${pkgs.headscale.src}/LICENSE $out/licenses/headscale-LICENSE

  cp -r ${../deploy} $out/deploy
  chmod -R u+w $out
  chmod +x $out/deploy/*.sh
''
