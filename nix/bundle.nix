# Deployable bundle directory: tabnet, static headscale binary, licenses, and deploy scripts.
{
  pkgs,
  tabnet,
  headscale,
}:
pkgs.runCommand "tabnet-bundle-${tabnet.version}" { } ''
  mkdir -p $out/bin $out/licenses
  cp ${tabnet}/bin/tabnet $out/bin/
  cp ${headscale}/bin/headscale $out/bin/

  # Include headscale's BSD license alongside the bundled binary.
  cp ${pkgs.headscale.src}/LICENSE $out/licenses/headscale-LICENSE

  cp -r ${../deploy} $out/deploy
  chmod -R u+w $out
  chmod +x $out/deploy/*.sh
''
