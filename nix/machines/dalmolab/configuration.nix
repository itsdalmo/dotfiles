{
  config,
  lib,
  pkgs,
  ...
}:
let
  hostName = "dalmolab";
  user = "dalmo";
in
{
  imports = [
    ../../nix.nix
    ../../nixos.nix
    ./hardware-configuration.nix
  ];

  home-manager = {
    useGlobalPkgs = true;
    useUserPackages = true;
    users."${user}" = import ../../home.nix;
    extraSpecialArgs = {
      user = user;
    };
  };

  nix.buildMachines = [
    {
      hostName = "dalmobox.wombat-woodpecker.ts.net";
      sshKey = "/root/.ssh/id_nixremote";
      sshUser = "nix-ssh";
      protocol = "ssh-ng";
      publicHostKey = "c3NoLWVkMjU1MTkgQUFBQUMzTnphQzFsWkRJMU5URTVBQUFBSUxEN2lBeWwyVE1Ld2ZUcEZFcU4yeS9zQ2lGWmUrSDZDWWJuaThVa2NwRSsgcm9vdEBkYWxtb2JveAo=";
      maxJobs = 4;
      systems = [
        "aarch64-linux"
        "i686-linux"
        "x86_64-linux"
      ];
      supportedFeatures = [ "kvm" ];
    }
  ];
  nix.distributedBuilds = true;
  nix.settings.builders-use-substitutes = true;
  nix.settings.max-jobs = 0; # Force all builds to use remote builders

  # Create a group which will have read access to the k3s config
  users.groups.k3s = { };

  users.users."${user}" = {
    home = "/home/${user}";
    shell = pkgs.zsh;
    initialPassword = "";
    isNormalUser = true;
    extraGroups = [
      "wheel"
      "networkmanager"
      "k3s"
    ];
    openssh.authorizedKeys.keys = [
      "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBSRWGrBG1gY2Sz8CdPqnqKiJJXqpG1+RgJ5cHXZluIU"
      "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBPzEKT/ZL+7hKaS/7wvH2UKuTUJVeX4FMUc6jMx5UfN52UukTBrRkkk3yJkM8Bw90T5CW1pNifFvjCkXQY0Zr8A=" # dalmophone17 (Termius)
    ];
  };

  environment.systemPackages = with pkgs; [
    ghostty
  ];

  networking.hostName = hostName;

  # Use the systemd-boot EFI boot loader.
  boot.loader.systemd-boot.enable = true;
  boot.loader.efi.canTouchEfiVariables = true;

  # Enable aarch64-linux emulation
  boot.binfmt.emulatedSystems = [ "aarch64-linux" ];
  boot.binfmt.addEmulatedSystemsToNixSandbox = true;

  # Enable bluetooth
  hardware.bluetooth = {
    enable = true;
    powerOnBoot = true;
  };

  # Install tailscale
  services.tailscale.enable = true;

  # Run single-node k3s for itsdalmo/apps instead of Docker (nixos.nix enables
  # Docker by default). Pin the minor version so system.autoUpgrade does not
  # advance Kubernetes minor releases unattended. Disable servicelb so DNAT
  # rules cannot bypass the tailscale0-only firewall, and disable bundled
  # Traefik so Flux manages Traefik alongside the apps.
  virtualisation.docker.enable = lib.mkForce false;

  services.k3s = {
    enable = true;
    role = "server";
    package = pkgs.k3s_1_35;
    extraFlags = [
      "--disable=traefik"
      "--disable=servicelb"
      "--write-kubeconfig-mode=0640"
      "--write-kubeconfig-group=k3s"
      "--tls-san=dalmolab"
      "--tls-san=dalmolab.wombat-woodpecker.ts.net"
      "--tls-san=100.97.238.115"
    ];
  };

  # Trust k3s Flannel/CNI interfaces so pod-to-service and pod-to-host traffic
  # works with the NixOS firewall enabled.
  networking.firewall.trustedInterfaces = [
    "cni0"
    "flannel.1"
  ];

  # The Salus HomeKit bridge runs in k3s (itsdalmo/apps, salus/) with
  # hostNetwork, so it can advertise itself over mDNS on the LAN. Only open
  # on the LAN, where Apple Home connects.
  networking.firewall.interfaces.enp1s0 = {
    allowedTCPPorts = [
      51827 # HomeKit
    ];
    allowedUDPPorts = [
      5353 # mDNS
    ];
  };

  # Web apps (itsdalmo/apps) run in k3s behind Traefik (hostNetwork: true), so
  # this decides where both Traefik (80/443) and the k3s API (6443) are
  # reachable: only over Tailscale.
  networking.firewall.interfaces.tailscale0.allowedTCPPorts = [
    80
    443
    6443
  ];

  # Automatic system updates at 5 AM
  system.autoUpgrade = {
    enable = true;
    flake = "github:itsdalmo/dotfiles#dalmolab";
    dates = "06:00";
    operation = "boot";
    allowReboot = true;
  };
}
