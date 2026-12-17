# Overlay that adds my custom derivations to nixpkgs.
inputs: final: prev: {
  unstable = (
    import inputs.nixpkgs-unstable {
      system = prev.stdenv.hostPlatform.system;
      config = prev.config;
    }
  );

  # Custom packages
  cloud-vault = final.callPackage ../pkgs/cloud-vault { };
  dalmovim = final.callPackage ../pkgs/dalmovim { };
  github-work = final.callPackage ../pkgs/github-work { };
  tfcheck = final.callPackage ../pkgs/tfcheck { };
}
