{
  description = "Nix as a package manager";

  inputs = {
    nixpkgs = {
      url = "github:nixos/nixpkgs/nixos-26.11";
    };
    nixpkgs-darwin = {
      url = "github:nixos/nixpkgs/nixpkgs-26.11";
    };
    nixpkgs-unstable = {
      url = "github:nixos/nixpkgs/nixpkgs-unstable";
    };
    home-manager = {
      url = "github:nix-community/home-manager/release-26.11";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    home-manager-darwin = {
      url = "github:nix-community/home-manager/release-26.11";
      inputs.nixpkgs.follows = "nixpkgs-darwin";
    };
    darwin = {
      url = "github:LnL7/nix-darwin/nix-darwin-26.11";
      inputs.nixpkgs.follows = "nixpkgs-darwin";
    };
    noctalia = {
      url = "github:noctalia-dev/noctalia/v5.5.0";
    };
  };

  outputs =
    {
      nixpkgs,
      nixpkgs-darwin,
      home-manager,
      home-manager-darwin,
      darwin,
      ...
    }@inputs:
    let
      isDarwin = system: (nixpkgs.lib.systems.elaborate system).isDarwin;

      # Helper function to create package sets
      mkPkgs =
        system:
        import (if isDarwin system then nixpkgs-darwin else nixpkgs) {
          inherit system;
          config = {
            allowUnfree = true;
          };
          overlays = [ (import ./nix/overlays inputs) ];
        };
      # Create home-manager configuration for system/user.
      mkHome =
        { system, user }:
        (if isDarwin system then home-manager-darwin else home-manager).lib.homeManagerConfiguration {
          pkgs = pkgsFor.${system};
          modules = [ ./nix/home.nix ];
          extraSpecialArgs = { inherit user inputs; };
        };
      # Helper function to add outputs for each supported system.
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      pkgsFor = nixpkgs.lib.genAttrs systems mkPkgs;
      forEachSystem = f: nixpkgs.lib.mapAttrs (_: f) pkgsFor;
    in
    {
      # Share the same platform-specific package sets used by the machines.
      legacyPackages = pkgsFor;

      formatter = forEachSystem (pkgs: pkgs.nixfmt);

      packages = forEachSystem (pkgs: {
        cloud-vault = pkgs.cloud-vault;
        dalmovim = pkgs.dalmovim;
        github-work = pkgs.github-work;
      });

      homeConfigurations = {
        "dalmo@arm64-darwin" = mkHome {
          system = "aarch64-darwin";
          user = "dalmo";
        };
        "dalmo@arm64-linux" = mkHome {
          system = "aarch64-linux";
          user = "dalmo";
        };
        "dalmo@amd64-linux" = mkHome {
          system = "x86_64-linux";
          user = "dalmo";
        };
      };

      darwinConfigurations = {
        dalmobook = darwin.lib.darwinSystem {
          pkgs = pkgsFor.aarch64-darwin;
          modules = [
            ./nix/machines/dalmobook/configuration.nix
            home-manager-darwin.darwinModules.home-manager
          ];
        };
        macos-vm = darwin.lib.darwinSystem {
          pkgs = pkgsFor.aarch64-darwin;
          modules = [
            ./nix/machines/macos-vm/configuration.nix
            home-manager-darwin.darwinModules.home-manager
          ];
        };
      };

      nixosConfigurations = {
        dalmobox = nixpkgs.lib.nixosSystem {
          pkgs = pkgsFor.x86_64-linux;
          specialArgs = { inherit inputs; };
          modules = [
            ./nix/machines/dalmobox/configuration.nix
            home-manager.nixosModules.home-manager
            inputs.noctalia.nixosModules.default
            {
              home-manager.sharedModules = [ inputs.noctalia.homeModules.default ];
            }
          ];
        };
        dalmolab = nixpkgs.lib.nixosSystem {
          pkgs = pkgsFor.x86_64-linux;
          modules = [
            ./nix/machines/dalmolab/configuration.nix
            home-manager.nixosModules.home-manager
          ];
        };
        nixos-vm = nixpkgs.lib.nixosSystem {
          pkgs = pkgsFor.aarch64-linux;
          modules = [
            ./nix/machines/nixos-vm/configuration.nix
            home-manager.nixosModules.home-manager
          ];
        };
      };
    };
}
