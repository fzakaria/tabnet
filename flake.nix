{
  description = "A private network whose members are browser tabs";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs =
    {
      self,
      nixpkgs,
    }:
    let
      # The gate runs headscale as its child, and the machine a network
      # is deployed to is x86-64 Linux.
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
      packages = self.packages.${system};

      # A program of the flake's as something `nix run` takes.
      app = program: {
        type = "app";
        program = pkgs.lib.getExe program;
      };
    in
    {
      packages.${system} = rec {
        # the node: Tailscale's client as WebAssembly, for the page
        node = import ./nix/node.nix { inherit pkgs; };

        # the gate: the site, the door, the relay, and headscale's parent
        tabnet = import ./nix/package.nix { inherit pkgs node; };
        default = tabnet;

        # the gate, a headscale that links against nothing, and the
        # deployment's files, as the directory the network's machine gets
        bundle = import ./nix/bundle.nix {
          inherit pkgs tabnet;
          headscale = import ./nix/headscale.nix { inherit pkgs; };
        };
      };

      apps.${system} = {
        # the whole network on this machine: `nix run .#dev`
        dev = app (
          import ./nix/dev.nix {
            inherit pkgs;
            inherit (packages) tabnet;
          }
        );

        # copy the bundle to a machine and set the machine up:
        # `nix run .#deploy -- tabnet.exe.xyz https://tabnet.exe.xyz`
        deploy = app (
          import ./nix/deploy.nix {
            inherit pkgs;
            inherit (packages) bundle;
          }
        );

        # the site's icons, redrawn from web/mark.svg: `nix run .#icons`
        icons = app (import ./nix/icons.nix { inherit pkgs; });
      };

      checks.${system} = {
        # the Go tests run as the gate builds, two real nodes on a real
        # headscale among them, and the bundle is what would be deployed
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
