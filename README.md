# dotfiles

My setup for development on macOS (and NixOS).

## Installation

### MacOS

```sh
# Run the bootstrap script
/bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/itsdalmo/dotfiles/refs/heads/master/scripts/bootstrap_macos.sh)"

# Run the initial install
nix run nix-darwin -- switch --flake github:itsdalmo/dotfiles#dalmobook

# Afterwards we can use darwin-rebuild directly
darwin-rebuild switch --flake github:itsdalmo/dotfiles#dalmobook
```

After rebooting, complete the following manual steps:

- System settings:
  - `Displays > Night Shift > Schedule: Sunset to Sunrise`
  - `Sound > Show volume in menu bar`
  - Enable "stacks" on the desktop.

### NixOS

```sh
# Run the bootstrap script
bash -c "$(curl -fsSL https://raw.githubusercontent.com/itsdalmo/dotfiles/refs/heads/master/scripts/bootstrap_nixos.sh)"

# Run the initial install with a reboot
nixos-rebuild boot --flake github:itsdalmo/dotfiles#nixos-vm && reboot

# Do normal rebuilds to update
sudo nixos-rebuild switch --flake github:itsdalmo/dotfiles#nixos-vm
```

### VM (NixOS)

```sh
# Create the vm
./scripts/vm.sh create ~/Desktop/isos/nixos-minimal-24.05.6668.e8c38b73aeb2-aarch64-linux.iso

# Install nixos (after you have manually set the root password)
./scripts/vm.sh install

# Rebuild and reboot
./scripts/vm.sh rebuild-and-reboot

# Rebuild on updates
./scripts/vm.sh rebuild
```

## AWS role sessions

Run `awsv ROLE_PROFILE -- command [args...]` to give a process temporary AWS
credentials, or `awsv ROLE_PROFILE` to open a shell. AWS CLI resolves the role
and MFA device from the existing profiles in `~/.aws/config`. The source
profile reads its static key pair from a passphrase-encrypted age file.

To migrate an existing aws-vault file store, open a Bash shell with
`nix shell nixpkgs#aws-vault nixpkgs#age --command bash`. Set
`source_profile` below to the profile that owns the key pair. Its role
profiles should already specify `source_profile`, `role_arn` and `mfa_serial`.

```bash
(
  set -euo pipefail
  set +x
  umask 077
  source_profile=YOUR_SOURCE_PROFILE
  directory="$HOME/.config/awsv"
  key_file="$directory/$source_profile.json.age"
  mkdir -p "$directory"
  if [[ -e "$key_file" ]]; then echo "Already exists: $key_file" >&2; exit 1; fi

  # Unlock the old store before age prompts for the new passphrase.
  credentials=$(AWS_VAULT_BACKEND=file aws-vault export --no-session --format=json "$source_profile")
  printf '%s\n' "$credentials" | age --passphrase -o "$key_file"
  unset credentials
  aws configure set credential_process "age --decrypt \"$key_file\"" --profile "$source_profile"
)
```

Verify the role with `awsv ROLE_PROFILE -- aws sts get-caller-identity` before
retiring the old store. Use an interactive terminal over SSH. AWS CLI caches
role sessions under `~/.aws/cli/cache` and may unlock the source file even
when it reuses a session. The child process inherits credentials with a fixed
expiry, so a long-running command needs a role session that covers its runtime.

## Comparing generations

In order to compare generations we can first build the derivation and then look at the diff:

```sh
# Build the derivation
darwin-rebuild build --flake .#dalmobook

# Compare with the current system
nix store diff-closures /run/current-system ./result
```

## Shared packages in other repositories

Use `legacyPackages.${system}` to get the same package set as the machine
configurations, including `allowUnfree`, custom packages, and `pkgs.unstable`.
Linux uses the locked `nixpkgs` input; macOS uses `nixpkgs-darwin`.
Both platforms use the shared `nixpkgs-unstable` input for `pkgs.unstable`.

A project can expose development shells for all supported systems without its
own nixpkgs input or platform selection:

```nix
{
  inputs.dotfiles.url = "github:itsdalmo/dotfiles";

  outputs = { dotfiles, ... }: {
    devShells = builtins.mapAttrs (_: pkgs: {
      default = pkgs.mkShell {
        packages = [ pkgs.git pkgs.go ];
      };
    }) dotfiles.legacyPackages;
  };
}
```

Run `nix develop` to select the shell for the current system. If a project already
has a per-system helper, use `pkgs = dotfiles.legacyPackages.${system};` inside it.

Commit the project's `flake.lock`. Updating dotfiles does not automatically
change existing project locks; run `nix flake update dotfiles` in each project
to adopt a newer revision. Projects share the pins when they lock the same
dotfiles revision.

`legacyPackages` only covers packages. Projects that need `nixpkgs.lib` (e.g.
`nixosSystem`) or third-party flakes that take a nixpkgs input should follow the
pins instead, e.g. `inputs.nixpkgs.follows = "dotfiles/nixpkgs";`. That is the
Linux pin, so projects that also run on macOS need
`inputs.nixpkgs-darwin.follows = "dotfiles/nixpkgs-darwin";` as well.
