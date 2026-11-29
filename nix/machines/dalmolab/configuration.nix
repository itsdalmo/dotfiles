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
      "docker"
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

  # The Salus HomeKit bridge runs in Docker Compose (itsdalmo/apps, salus/) with
  # host networking, so it can advertise itself over mDNS on the LAN. Only open
  # on the LAN, where Apple Home connects.
  networking.firewall.interfaces.enp1s0 = {
    allowedTCPPorts = [
      51827 # HomeKit
    ];
    allowedUDPPorts = [
      5353 # mDNS
    ];
  };

  # Web apps (itsdalmo/apps) run with Docker Compose. Traefik uses host networking,
  # so this decides where they are reachable: only over Tailscale.
  networking.firewall.interfaces.tailscale0.allowedTCPPorts = [
    80
    443
  ];

  # The OpenTelemetry Collector (itsdalmo/apps, observability/) uses host
  # networking and receives OTLP/HTTP on the gateway of the apps-telemetry
  # bridge, so only containers on that network can send telemetry.
  networking.firewall.interfaces.br-otel.allowedTCPPorts = [ 4318 ];

  # The Collector reads the containers' logs from Docker's JSON files (the
  # NixOS default is journald). Existing containers keep their driver until
  # they are recreated.
  virtualisation.docker.logDriver = "json-file";
  virtualisation.docker.daemon.settings.log-opts = {
    max-size = "10m";
    max-file = "3";
  };

  # Deploys the web apps in itsdalmo/apps when main changes: every two minutes it
  # fetches main into a checkout of its own and runs scripts/pull-deploy.sh,
  # which builds and starts each app whose directory changed and goes back to
  # the previous images if /up fails (see "When main changes" in the apps
  # README). It's in the docker group, so it's as trusted as root: it only runs
  # what has been merged to main.
  #
  # Once, after switching:
  #   sudo -u apps-deploy ssh-keygen -t ed25519 -N "" -C apps-deploy@dalmolab -f /var/lib/apps-deploy/.ssh/id_ed25519
  #   gh repo deploy-key add <(sudo cat /var/lib/apps-deploy/.ssh/id_ed25519.pub) -R itsdalmo/apps -t "apps-deploy on dalmolab"
  # and copy litestream.env and meldfra.env from ~/.config/apps on dalmobox to
  # /var/lib/apps-deploy/.config/apps/ (owned by apps-deploy, mode 0600). It
  # doesn't run until the key exists.
  users.users.apps-deploy = {
    isSystemUser = true;
    group = "apps-deploy";
    extraGroups = [ "docker" ];
    home = "/var/lib/apps-deploy";
    createHome = true;
  };
  users.groups.apps-deploy = { };

  systemd.tmpfiles.rules = [
    "d /var/lib/apps-deploy/.ssh 0700 apps-deploy apps-deploy -"
    "d /var/lib/apps-deploy/.config 0700 apps-deploy apps-deploy -"
    "d /var/lib/apps-deploy/.config/apps 0700 apps-deploy apps-deploy -"
  ];

  programs.ssh.knownHosts."github.com".publicKey =
    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl";

  systemd.services.apps-deploy = {
    description = "Deploy the web apps from main in itsdalmo/apps";
    requires = [ "docker.service" ];
    after = [
      "docker.service"
      "network-online.target"
    ];
    wants = [ "network-online.target" ];
    unitConfig.ConditionPathExists = "/var/lib/apps-deploy/.ssh/id_ed25519";
    path = with pkgs; [
      bash
      config.virtualisation.docker.package
      coreutils
      curl
      git
      gnugrep
      gnused
      jq
      openssh
    ];
    environment.GIT_SSH_COMMAND = "ssh -i /var/lib/apps-deploy/.ssh/id_ed25519 -o IdentitiesOnly=yes";
    serviceConfig = {
      Type = "oneshot";
      User = "apps-deploy";
      Group = "apps-deploy";
      WorkingDirectory = "/var/lib/apps-deploy";
      # Update the checkout first, so the script that runs is the one on main.
      ExecStartPre = pkgs.writeShellScript "apps-deploy-fetch" ''
        set -euo pipefail
        if [ ! -d apps/.git ]; then
          git clone --quiet git@github.com:itsdalmo/apps.git apps
        fi
        git -C apps fetch --quiet origin main
        git -C apps checkout --quiet --force --detach FETCH_HEAD
        git -C apps clean --quiet -ffdx
      '';
      ExecStart = "/var/lib/apps-deploy/apps/scripts/pull-deploy.sh";
    };
  };

  systemd.timers.apps-deploy = {
    wantedBy = [ "timers.target" ];
    timerConfig.OnCalendar = "*:0/2";
  };

  # Automatic system updates at 5 AM
  system.autoUpgrade = {
    enable = true;
    flake = "github:itsdalmo/dotfiles#dalmolab";
    dates = "06:00";
    operation = "boot";
    allowReboot = true;
  };
}
