package azv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/itsdalmo/dotfiles/cloud-vault/internal/agevault"
	"github.com/itsdalmo/dotfiles/cloud-vault/internal/tty"
	"golang.org/x/term"
)

const usageText = `Usage:
  azv PROFILE [-- COMMAND [ARG ...]]
`

// Runner holds azv's dependencies for execution and testing.
type Runner struct {
	Vault      *Vault
	Prompt     tty.Prompter
	Environ    func() []string
	RunCommand func(ctx context.Context, argv []string, env []string) error
	Stderr     io.Writer
}

// Run parses CLI arguments, decrypts the Azure profile into a temporary
// AZURE_CONFIG_DIR, runs the command or shell, and saves back any changes.
func (r *Runner) Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(r.stderr(), usageText)
		return &agevault.ExitError{Code: 2}
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(r.stderr(), usageText)
		return nil
	}
	if strings.HasPrefix(args[0], "-") {
		fmt.Fprint(r.stderr(), usageText)
		return &agevault.ExitError{Code: 2}
	}

	profile := args[0]
	if err := agevault.ValidateName(profile, "profile"); err != nil {
		return err
	}

	cmdArgs := args[1:]
	if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
		cmdArgs = cmdArgs[1:]
	}
	if len(cmdArgs) == 0 {
		cmdArgs = []string{agevault.DefaultShell()}
	}

	existed, err := r.Vault.Exists(profile)
	if err != nil {
		return err
	}

	var passphrase string
	var initialTar []byte
	if existed {
		passphrase, err = r.Prompt.ReadSecret(fmt.Sprintf("Enter passphrase for %s: ", profile))
		if err != nil {
			return fmt.Errorf("read passphrase: %w", err)
		}
		if passphrase == "" {
			return errors.New("passphrase is required")
		}
		initialTar, err = r.Vault.DecryptArchive(profile, passphrase)
		if err != nil {
			return err
		}
		defer clear(initialTar)
	} else {
		passphrase, err = r.Prompt.ReadSecret(fmt.Sprintf("Enter new passphrase for %s: ", profile))
		if err != nil {
			return fmt.Errorf("read passphrase: %w", err)
		}
		if passphrase == "" {
			return errors.New("passphrase must not be empty")
		}
		confirm, err := r.Prompt.ReadSecret("Confirm passphrase: ")
		if err != nil {
			return fmt.Errorf("confirm passphrase: %w", err)
		}
		if passphrase != confirm {
			return errors.New("passphrases do not match")
		}
	}

	sessionDir, err := r.Vault.CreateSessionDir()
	if err != nil {
		return err
	}
	defer CleanupSessionDir(sessionDir)

	if existed {
		if err := UnpackDir(initialTar, sessionDir); err != nil {
			return fmt.Errorf("unpack profile %q: %w", profile, err)
		}
	}

	// Re-pack immediately after unpack so change detection compares the exact
	// canonical bytes produced by PackDir.
	beforeTar, _, err := PackDir(sessionDir)
	if err != nil {
		return fmt.Errorf("snapshot session dir: %w", err)
	}
	defer clear(beforeTar)

	env := buildChildEnv(r.environ(), sessionDir, defaultExtensionDir())
	cmdErr := r.runCommand(ctx, cmdArgs, env)

	afterTar, count, packErr := PackDir(sessionDir)
	if packErr != nil {
		if cmdErr != nil {
			fmt.Fprintf(r.stderr(), "azv: warning: pack updated session: %v\n", packErr)
			return cmdErr
		}
		return fmt.Errorf("pack updated session: %w", packErr)
	}
	defer clear(afterTar)

	shouldSave := (existed && !bytes.Equal(beforeTar, afterTar)) || (!existed && count > 0)
	if shouldSave {
		if saveErr := r.Vault.EncryptArchive(profile, afterTar, passphrase); saveErr != nil {
			if cmdErr != nil {
				fmt.Fprintf(r.stderr(), "azv: warning: save updated session: %v\n", saveErr)
				return cmdErr
			}
			return fmt.Errorf("save updated session: %w", saveErr)
		}
	}

	return cmdErr
}

func (r *Runner) environ() []string {
	if r.Environ != nil {
		return r.Environ()
	}
	return os.Environ()
}

func (r *Runner) stderr() io.Writer {
	if r.Stderr != nil {
		return r.Stderr
	}
	return os.Stderr
}

func (r *Runner) runCommand(ctx context.Context, argv []string, env []string) error {
	if r.RunCommand != nil {
		return r.RunCommand(ctx, argv, env)
	}
	return RunChild(ctx, argv, env)
}

// RunChild runs argv with env attached to stdio, forwarding termination signals
// while letting an interactive child handle Ctrl-C without killing azv before
// cleanup and re-encryption.
func RunChild(_ context.Context, argv []string, env []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	if err := cmd.Start(); err != nil {
		return err
	}

	done := make(chan struct{})
	stdinIsTTY := term.IsTerminal(int(os.Stdin.Fd()))
	go func() {
		for {
			select {
			case sig := <-sigCh:
				if sig == syscall.SIGINT && stdinIsTTY {
					// Terminal already delivered SIGINT to the foreground process group.
					continue
				}
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	close(done)
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return &agevault.ExitError{Code: exitErr.ExitCode()}
	}
	return err
}

func defaultExtensionDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".azure", "cliextensions")
}

func buildChildEnv(base []string, configDir, extDir string) []string {
	out := make([]string, 0, len(base)+3)
	hasExtDir := false
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "AZURE_CONFIG_DIR", "AZURE_CORE_ENCRYPT_TOKEN_CACHE":
			continue
		case "AZURE_EXTENSION_DIR":
			hasExtDir = true
		}
		out = append(out, entry)
	}
	out = append(out,
		"AZURE_CONFIG_DIR="+configDir,
		"AZURE_CORE_ENCRYPT_TOKEN_CACHE=false",
	)
	if !hasExtDir && extDir != "" {
		out = append(out, "AZURE_EXTENSION_DIR="+extDir)
	}
	return out
}
