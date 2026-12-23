{
  config,
  user,
  pkgs,
  ...
}:
let
  homeDirectory = if pkgs.stdenv.hostPlatform.isDarwin then "/Users/${user}" else "/home/${user}";

  # Codex follows symlinked skill directories, but skips a SKILL.md that is
  # itself a symlink. Materialize the skill tree so every skill definition is
  # a regular file in the store output.
  agentSkills = pkgs.runCommand "agent-skills" { } ''
    mkdir -p "$out"
    cp -RL ${../files/.agents/skills}/. "$out/"
  '';

  opencodeWrapped = pkgs.symlinkJoin {
    name = "opencode-wrapped";
    paths = [ pkgs.unstable.opencode ];
    buildInputs = [ pkgs.makeWrapper ];
    postBuild = ''
      wrapProgram $out/bin/opencode \
        --set OPENCODE_EXPERIMENTAL_LSP_TOOL true \
        --set OPENCODE_DISABLE_LSP_DOWNLOAD true \
        --prefix PATH : ${
          pkgs.lib.makeBinPath [
            pkgs.gopls
            pkgs.gofumpt
            pkgs.grafana-alloy
            pkgs.jsonnet
            pkgs.prettier
            pkgs.shfmt
            pkgs.stylua
            pkgs.opentofu
          ]
        }
    '';
  };
in
{
  home.stateVersion = "23.11";
  home.username = user;
  home.homeDirectory = homeDirectory;

  home.sessionPath = [
    "$HOME/bin"
    "$HOME/go/bin"
  ];
  home.sessionVariables = {
    LANG = "en_US.UTF-8";
    LC_ALL = "en_US.UTF-8";
    LC_CTYPE = "en_US.UTF-8";
    AWS_DEFAULT_REGION = "eu-west-1";
    AWS_PAGER = "";
    # The keychain and gnome-keyring ask for their password in a window, which
    # doesn't show over ssh. The file backend asks in the terminal instead.
    AWS_VAULT_BACKEND = "file";
    DOTNET_ROOT = "${pkgs.dotnetCorePackages.sdk_10_0}/share/dotnet";
    # Other programs mostly open temporary files, which can have secrets (e.g. sops
    # and kubectl edit). --clean skips the config, which would keep them in undo files,
    # shada, logs and the clipboard. git and zk have their own setting, and use nvim.
    EDITOR = "nvim --clean -n";
    GOPATH = "$HOME/go";
    PAGER = "less -FirSwX";
    RIPGREP_CONFIG_PATH = "${config.xdg.configHome}/ripgrep/ripgreprc";
    ZK_NOTEBOOK_DIR = "${homeDirectory}/code/github.com/itsdalmo/notebook";
  };

  home.shellAliases = {
    awsv = "aws-vault exec";
    cat = "bat";
    g = "git";
    gc = "git checkout";
    gg = "lazygit";
    gl = "git log --oneline --graph --max-count 20";
    gs = "git status";
    k = "kubectl";
    l = "ll";
    tf = "tofu";
  };

  # FIXME: Workaround since we cannot set the correct mode on symlinks (see SO answer):
  # https://github.com/nix-community/home-manager/issues/322#issuecomment-1856128020
  home.file =
    let
      files = [
        {
          name = ".ssh/config";
          permissions = "600";
        }
        {
          name = ".ssh/allowed_signers";
          permissions = "644";
        }
        {
          name = ".ssh/authorized_keys";
          permissions = "600";
        }
      ];
      copy = file: {
        name = file.name + "_source";
        value = {
          source = ../files + ("/" + file.name);
          onChange = "cp -f $HOME/${file.name}_source $HOME/${file.name} && chmod ${file.permissions} $HOME/${file.name}";
        };
      };
    in
    builtins.listToAttrs (map copy files)
    // {
      ".agents/skills".source = agentSkills;
    };

  xdg.enable = true;
  xdg.configFile = {
    "fd".source = ../files/.config/fd;
    "ghostty/config".source = ../files/.config/ghostty/config;
    "git".source = ../files/.config/git;
    "ideavim".source = ../files/.config/ideavim;
    "nix".source = ../files/.config/nix;
    "opencode/opencode.json".source = ../files/.config/opencode/opencode.json;
    "opencode/tui.json".source = ../files/.config/opencode/tui.json;
    "ripgrep".source = ../files/.config/ripgrep;
    "starship.toml".source = ../files/.config/starship.toml;
    "wezterm".source = ../files/.config/wezterm;
    "zed/keymap.json".source = ../files/.config/zed/keymap.json;
    "zed/settings.json".source = ../files/.config/zed/settings.json;
    "zk".source = ../files/.config/zk;

    # Home manager wants to install the theme under the bat directory
    "bat/config".source = ../files/.config/bat/config;

    # Lazygit stores its state in the directory
    "lazygit/config.yml".source = ../files/.config/lazygit/config.yml;
  }
  // (
    if pkgs.stdenv.hostPlatform.isDarwin then
      {
        "ghostty/macos".source = ../files/.config/ghostty/macos;
      }
    else
      { }
  );

  home.packages = with pkgs; [
    apko
    aws-vault
    awscli2
    azure-cli
    chart-testing
    colima
    cosign
    dalmovim
    dive
    docker-client
    dotnetCorePackages.sdk_10_0
    eza
    fd
    gh
    git
    github-work
    gnumake
    go
    go-task
    goreleaser
    jq
    kind
    kubectl
    kubernetes-helm
    lazygit
    melange
    nodejs_24
    omnisharp-roslyn
    opencodeWrapped
    opentofu
    oras
    postgresql
    presenterm
    python3
    renovate
    ripgrep
    skopeo
    tanka
    teleport
    tfcheck
    tflint
    trivy
    typescript
    yubikey-manager
    zizmor
    zk
  ];

  programs.claude-code = {
    enable = true;
    package = pkgs.unstable.claude-code;
    settings = {
      theme = "dark";
      # No co-author trailer on commits or footer on pull requests.
      attribution = {
        commit = "";
        pr = "";
      };
    };
  };

  # Let Home Manager install and manage itself.
  programs.home-manager.enable = true;

  programs.fish = {
    enable = true;
    generateCompletions = false;
    interactiveShellInit = ''
      set fish_greeting ""

      if test (uname) = Darwin
          switch (uname -m)
              case arm64
                  eval (/opt/homebrew/bin/brew shellenv)
              case x86_64
                  eval (/usr/local/bin/brew shellenv)
          end
      end
    '';
    functions = {
      ll = ''
        eza -la --icons --group-directories-first $argv
      '';
      tree = ''
        eza -l --tree --icons --only-dirs --level 2 $argv
      '';
      fish_user_key_bindings = ''
        fish_vi_key_bindings
        fzf_key_bindings
      '';
    };
  };

  programs.bash = {
    enable = true;
    initExtra = ''
      case "$(uname)" in
        Darwin)
          case "$(uname -m)" in
            arm64)
              eval "$(/opt/homebrew/bin/brew shellenv)"
              ;;
            x86_64)
              eval "$(/usr/local/bin/brew shellenv)"
              ;;
          esac

          ;;
      esac

      ll() {
        eza -la --icons --group-directories-first "$@"
      }

      tree() {
        eza -l --tree --icons --only-dirs --level 2 "$@"
      }

    '';
  };

  programs.zsh = {
    enable = true;
    dotDir = "${config.xdg.configHome}/zsh";
    history = {
      append = true;
      size = 100000;
      save = 100000;
    };
    initContent = ''
      case "$(uname)" in
        Darwin)
          case "$(uname -m)" in
            arm64)
              eval "$(/opt/homebrew/bin/brew shellenv)"
              ;;
            x86_64)
              eval "$(/usr/local/bin/brew shellenv)"
              ;;
          esac
          ;;
      esac

      unalias ll 2>/dev/null || true

      ll() {
        eza -la --icons --group-directories-first "$@"
      }

      tree() {
        eza -l --tree --icons --only-dirs --level 2 "$@"
      }
    '';
  };

  programs.fzf = {
    enable = true;
    enableBashIntegration = true;
    enableFishIntegration = true;
    enableZshIntegration = true;
    defaultCommand = "fd --follow --hidden";
    fileWidget = {
      command = "fd --follow --hidden .";
      options = [ "--preview 'bat --color=always {}' --preview-window '~3'" ];
    };
    defaultOptions = [
      "--highlight-line"
      "--info=inline-right"
      "--ansi"
      "--border=none"
      "--color=bg+:#283457"
      "--color=bg:#16161e"
      "--color=border:#27a1b9"
      "--color=fg:#c0caf5"
      "--color=gutter:#16161e"
      "--color=header:#ff9e64"
      "--color=hl+:#2ac3de"
      "--color=hl:#2ac3de"
      "--color=info:#545c7e"
      "--color=marker:#ff007c"
      "--color=pointer:#ff007c"
      "--color=prompt:#2ac3de"
      "--color=query:#c0caf5:regular"
      "--color=scrollbar:#27a1b9"
      "--color=separator:#ff9e64"
      "--color=spinner:#ff007c"
    ];
  };

  programs.zoxide = {
    enable = true;
    enableBashIntegration = true;
    enableFishIntegration = true;
    enableZshIntegration = true;
  };

  programs.bat = {
    enable = true;
    themes = {
      tokyonight = {
        src = pkgs.fetchFromGitHub {
          owner = "folke";
          repo = "tokyonight.nvim";
          rev = "c2725eb6d086c8c9624456d734bd365194660017";
          sha256 = "sha256-vKXlFHzga9DihzDn+v+j3pMNDfvhYHcCT8GpPs0Uxgg=";
        };
        file = "extras/sublime/tokyonight_night.tmTheme";
      };
    };
  };

  programs.starship = {
    enable = true;
    enableBashIntegration = true;
    enableFishIntegration = true;
    enableZshIntegration = true;
  };

  programs.direnv = {
    enable = true;
    nix-direnv.enable = true;
    enableBashIntegration = true;
    enableZshIntegration = true;
    package = pkgs.direnv;

    # Read-only as it is enabled by default:
    # enableFishIntegration = true;
  };
}
