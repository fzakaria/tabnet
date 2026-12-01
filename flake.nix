{
  description = "A private network of browser tabs";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs =
    {
      self,
      nixpkgs,
    }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
      packages = self.packages.${system};

      # Wrap a derivation as a `nix run` app.
      app = program: {
        type = "app";
        program = pkgs.lib.getExe program;
      };
    in
    {
      packages.${system} = rec {
        # Tailscale client (tsnet) compiled to WebAssembly for the browser.
        node = import ./nix/node.nix { inherit pkgs; };

        # Static tabnet server binary with embedded web assets.
        tabnet = import ./nix/package.nix { inherit pkgs node; };
        default = tabnet;

        # Deployable bundle: tabnet, static headscale binary, and systemd/setup scripts.
        bundle = import ./nix/bundle.nix {
          inherit pkgs tabnet;
          headscale = import ./nix/headscale.nix { inherit pkgs; };
        };
      };

      apps.${system} = {
        # Run locally at http://localhost:8080 (`nix run .#dev`).
        dev = app (
          import ./nix/dev.nix {
            inherit pkgs;
            inherit (packages) tabnet;
          }
        );

        # Deploy bundle over SSH (`nix run .#deploy -- tabnet.exe.xyz https://tabnet.exe.xyz`).
        deploy = app (
          import ./nix/deploy.nix {
            inherit pkgs;
            inherit (packages) bundle;
          }
        );

        # Regenerate PNG icons from web/mark.svg (`nix run .#icons`).
        icons = app (import ./nix/icons.nix { inherit pkgs; });
      };

      checks.${system} = {
        # Building `tabnet` runs the full Go test suite (including end-to-end headscale tests).
        inherit (packages) tabnet bundle;
      };

      formatter.${system} = import ./nix/formatter.nix { inherit pkgs; };

      devShells.${system}.default = pkgs.mkShell {
        packages = [
          pkgs.go
          pkgs.gopls
          pkgs.headscale
        ];
      };
    };
}
