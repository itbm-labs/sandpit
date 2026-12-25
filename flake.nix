# The Nix flake of Sandpit. docs/install.md tells how to use it.
#
#   nix build              build the package into ./result
#   nix develop            a shell with the tools of docs/dev/building.md
#   nixosModules.default   the option services.sandpit for NixOS
#
# When go.mod changes, vendorHash in packaging/nix/package.nix must change too.
# TestNixVendorHash in test/repofiles prints the new value. "nix flake update"
# takes a newer nixpkgs.
{
  description = "Sandboxes for coding agents";

  # The channel has the same content as the branch nixos-unstable on GitHub, but
  # the download has no rate limit. Only this branch has a Go that is new enough
  # for go.mod.
  inputs.nixpkgs.url = "https://channels.nixos.org/nixos-unstable/nixexprs.tar.xz";

  outputs =
    { self, nixpkgs }:
    let
      inherit (nixpkgs) lib;
      eachSystem = systems: f: lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      linux = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      darwin = [
        "x86_64-darwin"
        "aarch64-darwin"
      ];
    in
    {
      # On macOS, use Homebrew or the tarball: sandpit-vmm needs a signature
      # with an entitlement there.
      packages = eachSystem linux (pkgs: rec {
        sandpit = pkgs.callPackage ./packaging/nix/package.nix {
          src = self;
          commit = builtins.substring 0 12 (self.rev or "");
        };
        default = sandpit;
      });

      devShells = eachSystem (linux ++ darwin) (pkgs: {
        default = pkgs.mkShell {
          packages = [
            pkgs.go
            pkgs.gopls
            pkgs.gnumake
            pkgs.nodejs
            pkgs.python3
            pkgs.shellcheck
            pkgs.zstd
          ];
        };
      });

      nixosModules.default = import ./packaging/nix/module.nix self;

      formatter = eachSystem (linux ++ darwin) (pkgs: pkgs.nixfmt);
    };
}
