# headscale as a binary that links against nothing, for a machine that
# has no Nix store. nixpkgs' own build links against its glibc.
{ pkgs }:
pkgs.headscale.overrideAttrs (old: {
  env = (old.env or { }) // {
    CGO_ENABLED = 0;
  };

  # headscale's tests were run when nixpkgs built it; this build changes
  # only how the result is linked.
  doCheck = false;
})
