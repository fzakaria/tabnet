# Static headscale binary (CGO_ENABLED=0) for non-NixOS target hosts.
{ pkgs }:
pkgs.headscale.overrideAttrs (old: {
  env = (old.env or { }) // {
    CGO_ENABLED = 0;
  };

  # Upstream nixpkgs already runs headscale tests; we only disable CGO here.
  doCheck = false;
})
