package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/itsdalmo/dotfiles/awsv"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	vault, err := awsv.DefaultVault()
	if err != nil {
		fmt.Fprintln(os.Stderr, "awsv:", err)
		os.Exit(1)
	}

	runner := &awsv.Runner{
		Vault:    vault,
		Profiles: awsv.LoadRoleProfile,
		Assumer:  awsv.STSAssumer{},
		Prompt:   awsv.TTYPrompter{},
		Exec: func(argv []string, env []string) error {
			bin, err := exec.LookPath(argv[0])
			if err != nil {
				return err
			}
			return syscall.Exec(bin, argv, env)
		},
		Stderr: os.Stderr,
	}

	if err := runner.Run(ctx, os.Args[1:]); err != nil {
		var exitErr *awsv.ExitError
		if errors.As(err, &exitErr) {
			if exitErr.Err != nil {
				fmt.Fprintln(os.Stderr, "awsv:", exitErr.Err)
			}
			os.Exit(exitErr.Code)
		}
		fmt.Fprintln(os.Stderr, "awsv:", err)
		os.Exit(1)
	}
}
