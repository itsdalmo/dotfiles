package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/itsdalmo/dotfiles/cloud-vault/internal/agevault"
	"github.com/itsdalmo/dotfiles/cloud-vault/internal/azv"
	"github.com/itsdalmo/dotfiles/cloud-vault/internal/tty"
)

func main() {
	vault, err := azv.DefaultVault()
	if err != nil {
		fmt.Fprintln(os.Stderr, "azv:", err)
		os.Exit(1)
	}

	runner := &azv.Runner{
		Vault:  vault,
		Prompt: tty.PrompterImpl{},
		Stderr: os.Stderr,
	}

	if err := runner.Run(context.Background(), os.Args[1:]); err != nil {
		var exitErr *agevault.ExitError
		if errors.As(err, &exitErr) {
			if exitErr.Err != nil {
				fmt.Fprintln(os.Stderr, "azv:", exitErr.Err)
			}
			os.Exit(exitErr.Code)
		}
		fmt.Fprintln(os.Stderr, "azv:", err)
		os.Exit(1)
	}
}
