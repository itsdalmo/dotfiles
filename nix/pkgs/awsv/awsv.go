package awsv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const usageText = `Usage:
  awsv PROFILE [-- COMMAND [ARG ...]]
  awsv add [--force] SOURCE_PROFILE
`

// ExitError carries a specific process exit status.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// Runner holds awsv's dependencies for execution and testing.
type Runner struct {
	Vault    *Vault
	Profiles ProfileLoader
	Assumer  Assumer
	Prompt   Prompter
	Now      func() time.Time
	Environ  func() []string
	Exec     func(argv []string, env []string) error
	Stderr   io.Writer
}

// Run parses CLI arguments and executes either `add` or role-credential exec.
func (r *Runner) Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(r.stderr(), usageText)
		return &ExitError{Code: 2}
	}
	if args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(r.stderr(), usageText)
		return nil
	}
	if args[0] == "add" {
		return r.runAdd(args[1:])
	}
	if strings.HasPrefix(args[0], "-") {
		fmt.Fprint(r.stderr(), usageText)
		return &ExitError{Code: 2}
	}

	profileName := args[0]
	cmdArgs := args[1:]
	if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
		cmdArgs = cmdArgs[1:]
	}
	if len(cmdArgs) == 0 {
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "sh"
		}
		cmdArgs = []string{shell}
	}

	return r.runExec(ctx, profileName, cmdArgs)
}

func (r *Runner) runAdd(args []string) error {
	var force bool
	var positional []string
	for _, arg := range args {
		switch arg {
		case "-f", "--force":
			force = true
		case "-h", "--help":
			fmt.Fprint(r.stderr(), usageText)
			return nil
		default:
			if strings.HasPrefix(arg, "-") {
				return &ExitError{Code: 2, Err: fmt.Errorf("unknown flag: %s", arg)}
			}
			positional = append(positional, arg)
		}
	}
	if len(positional) != 1 {
		fmt.Fprint(r.stderr(), usageText)
		return &ExitError{Code: 2}
	}
	sourceProfile := positional[0]
	if err := validateName(sourceProfile, "source_profile"); err != nil {
		return err
	}

	path := r.Vault.SourcePath(sourceProfile)
	if !force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", path)
		}
	}

	accessKey, err := r.Prompt.ReadLine("AWS Access Key ID: ")
	if err != nil {
		return fmt.Errorf("read access key ID: %w", err)
	}
	secretKey, err := r.Prompt.ReadSecret("AWS Secret Access Key: ")
	if err != nil {
		return fmt.Errorf("read secret access key: %w", err)
	}
	if accessKey == "" || secretKey == "" {
		return errors.New("access key ID and secret access key are required")
	}

	passphrase, err := r.Prompt.ReadSecret("Enter passphrase: ")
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

	creds := SourceCredentials{
		Version:         1,
		AccessKeyID:     accessKey,
		SecretAccessKey: secretKey,
	}
	if err := r.Vault.SaveSource(sourceProfile, creds, passphrase); err != nil {
		return err
	}
	fmt.Fprintf(r.stderr(), "awsv: stored credentials for %q in %s\n", sourceProfile, path)
	return nil
}

func (r *Runner) runExec(ctx context.Context, profileName string, cmdArgs []string) error {
	profile, err := r.Profiles(ctx, profileName)
	if err != nil {
		return err
	}

	now := r.now()
	configHash := hashProfile(profile)
	cacheValid := r.Vault.HasValidCache(profile.Name, configHash, now)

	// Fail fast if no cache is usable and the source key file doesn't exist yet.
	if !cacheValid {
		srcPath := r.Vault.SourcePath(profile.SourceProfile)
		if _, err := os.Stat(srcPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("missing credentials file: %s", srcPath)
			}
			return fmt.Errorf("stat %s: %w", srcPath, err)
		}
	}

	passphrase, err := r.Prompt.ReadSecret(fmt.Sprintf("Enter passphrase for %s: ", profile.SourceProfile))
	if err != nil {
		return fmt.Errorf("read passphrase: %w", err)
	}
	if passphrase == "" {
		return errors.New("passphrase is required")
	}

	var session SessionCredentials
	var hit bool
	if cacheValid {
		session, hit, err = r.Vault.LoadSession(profile.Name, passphrase, now)
		if err != nil {
			return err
		}
	}

	if !hit {
		source, err := r.Vault.LoadSource(profile.SourceProfile, passphrase)
		if err != nil {
			return err
		}

		var mfaCode string
		if profile.MFASerial != "" {
			mfaCode, err = r.Prompt.ReadSecret(fmt.Sprintf("Enter MFA code for %s: ", profile.MFASerial))
			if err != nil {
				return fmt.Errorf("read MFA code: %w", err)
			}
			if mfaCode == "" {
				return errors.New("MFA code is required")
			}
		}

		session, err = r.Assumer.AssumeRole(ctx, profile, source, mfaCode, now)
		if err != nil {
			return err
		}

		if err := r.Vault.SaveSession(profile.Name, configHash, session, passphrase); err != nil {
			return fmt.Errorf("save session cache: %w", err)
		}
	}

	env := buildChildEnv(r.environ(), session, profile.Region)
	return r.Exec(cmdArgs, env)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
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

var strippedEnvKeys = map[string]bool{
	"AWS_ACCESS_KEY_ID":         true,
	"AWS_SECRET_ACCESS_KEY":     true,
	"AWS_SESSION_TOKEN":         true,
	"AWS_SECURITY_TOKEN":        true,
	"AWS_ACCOUNT_ID":            true,
	"AWS_CREDENTIAL_EXPIRATION": true,
	"AWS_PROFILE":               true,
	"AWS_DEFAULT_PROFILE":       true,
}

func buildChildEnv(base []string, session SessionCredentials, region string) []string {
	out := make([]string, 0, len(base)+6)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if strippedEnvKeys[key] {
			continue
		}
		if region != "" && (key == "AWS_REGION" || key == "AWS_DEFAULT_REGION") {
			continue
		}
		out = append(out, entry)
	}
	if region != "" {
		out = append(out, "AWS_REGION="+region, "AWS_DEFAULT_REGION="+region)
	}
	out = append(out,
		"AWS_ACCESS_KEY_ID="+session.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY="+session.SecretAccessKey,
		"AWS_SESSION_TOKEN="+session.SessionToken,
	)
	if !session.Expiration.IsZero() {
		out = append(out, "AWS_CREDENTIAL_EXPIRATION="+session.Expiration.UTC().Format(time.RFC3339))
	}
	return out
}
