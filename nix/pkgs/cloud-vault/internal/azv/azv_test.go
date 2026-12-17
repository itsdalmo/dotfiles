package azv

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsdalmo/dotfiles/cloud-vault/internal/agevault"
)

type fakePrompt struct {
	secrets []string
	prompts []string
}

func (f *fakePrompt) ReadLine(prompt string) (string, error) {
	return "", fmt.Errorf("unexpected ReadLine(%q)", prompt)
}

func (f *fakePrompt) ReadSecret(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.secrets) == 0 {
		return "", fmt.Errorf("unexpected ReadSecret(%q)", prompt)
	}
	v := f.secrets[0]
	f.secrets = f.secrets[1:]
	return v, nil
}

func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

func assertNoPlaintextSecrets(t *testing.T, root string, secrets ...string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, s := range secrets {
			if bytes.Contains(data, []byte(s)) {
				t.Errorf("found plaintext secret %q in %s", s, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

func TestAzureVaultLifecycle(t *testing.T) {
	tmp := t.TempDir()
	v := &Vault{
		ConfigDir:        filepath.Join(tmp, "config"),
		TempRoot:         filepath.Join(tmp, "runtime"),
		ScryptWorkFactor: 10,
	}
	if err := os.MkdirAll(v.TempRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Aborted first-time run (creates no tracked files) does not write archive.
	r := &Runner{
		Vault:  v,
		Prompt: &fakePrompt{secrets: []string{"azpass", "azpass"}},
		Environ: func() []string {
			return []string{"AZURE_CONFIG_DIR=/stale", "AZURE_CORE_ENCRYPT_TOKEN_CACHE=true"}
		},
		RunCommand: func(_ context.Context, _ []string, env []string) error {
			em := envMap(env)
			if !strings.HasPrefix(em["AZURE_CONFIG_DIR"], v.TempRoot) {
				t.Errorf("AZURE_CONFIG_DIR = %q, want prefix %q", em["AZURE_CONFIG_DIR"], v.TempRoot)
			}
			if em["AZURE_CORE_ENCRYPT_TOKEN_CACHE"] != "false" {
				t.Errorf("AZURE_CORE_ENCRYPT_TOKEN_CACHE = %q, want false", em["AZURE_CORE_ENCRYPT_TOKEN_CACHE"])
			}
			return nil
		},
		Stderr: io.Discard,
	}
	if err := r.Run(context.Background(), []string{"work", "--", "az", "login"}); err != nil {
		t.Fatalf("empty first run: %v", err)
	}
	if exists, _ := v.Exists("work"); exists {
		t.Fatalf("archive should not be created when no tracked files were written")
	}

	// 2. First-time login: writes tokens + ephemeral files; only tracked files encrypted.
	var seenSessionDir string
	r.Prompt = &fakePrompt{secrets: []string{"azpass", "azpass"}}
	r.RunCommand = func(_ context.Context, _ []string, env []string) error {
		dir := envMap(env)["AZURE_CONFIG_DIR"]
		seenSessionDir = dir
		info, err := os.Stat(dir)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("session dir perm = %v, err = %v", info.Mode().Perm(), err)
		}
		if err := os.WriteFile(filepath.Join(dir, "msal_token_cache.json"), []byte(`{"RefreshToken":"REFRESH_SECRET_1"}`), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "azureProfile.json"), []byte(`{"subscriptions":[{"name":"prod"}]}`), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "msal_http_cache.bin"), []byte("ephemeral"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "msal_token_cache.json.lockfile"), []byte("lock"), 0o600); err != nil {
			return err
		}
		return nil
	}
	if err := r.Run(context.Background(), []string{"work", "--", "az", "login"}); err != nil {
		t.Fatalf("first login run: %v", err)
	}
	if _, err := os.Stat(seenSessionDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session dir was not removed after exit: %v", err)
	}
	info, err := os.Stat(v.ArchivePath("work"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("archive stat err=%v perm=%v", err, info.Mode().Perm())
	}
	assertNoPlaintextSecrets(t, tmp, "REFRESH_SECRET_1", "azpass")

	// 3. Read-only run: unpacks tracked files only, does not rewrite archive.
	archiveBefore, err := os.ReadFile(v.ArchivePath("work"))
	if err != nil {
		t.Fatal(err)
	}
	r.Prompt = &fakePrompt{secrets: []string{"azpass"}}
	r.RunCommand = func(_ context.Context, _ []string, env []string) error {
		dir := envMap(env)["AZURE_CONFIG_DIR"]
		tok, err := os.ReadFile(filepath.Join(dir, "msal_token_cache.json"))
		if err != nil || !strings.Contains(string(tok), "REFRESH_SECRET_1") {
			t.Fatalf("expected decrypted token cache, got %q err=%v", tok, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "msal_http_cache.bin")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ephemeral file should not have been archived")
		}
		return nil
	}
	if err := r.Run(context.Background(), []string{"work", "--", "az", "account", "show"}); err != nil {
		t.Fatalf("read-only run: %v", err)
	}
	archiveAfter, err := os.ReadFile(v.ArchivePath("work"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(archiveBefore, archiveAfter) {
		t.Fatalf("archive should not be rewritten when tracked files did not change")
	}

	// 4. Token refresh + non-zero child exit: updated tokens ARE saved and exit code preserved.
	r.Prompt = &fakePrompt{secrets: []string{"azpass"}}
	r.RunCommand = func(_ context.Context, _ []string, env []string) error {
		dir := envMap(env)["AZURE_CONFIG_DIR"]
		if err := os.WriteFile(filepath.Join(dir, "msal_token_cache.json"), []byte(`{"RefreshToken":"REFRESH_SECRET_2"}`), 0o600); err != nil {
			return err
		}
		return &agevault.ExitError{Code: 42}
	}
	var exitErr *agevault.ExitError
	err = r.Run(context.Background(), []string{"work", "--", "sh", "-c", "exit 42"})
	if !errors.As(err, &exitErr) || exitErr.Code != 42 {
		t.Fatalf("expected ExitError(42), got %v", err)
	}
	assertNoPlaintextSecrets(t, tmp, "REFRESH_SECRET_1", "REFRESH_SECRET_2")

	// Verify refreshed token was persisted.
	r.Prompt = &fakePrompt{secrets: []string{"azpass"}}
	r.RunCommand = func(_ context.Context, _ []string, env []string) error {
		dir := envMap(env)["AZURE_CONFIG_DIR"]
		tok, err := os.ReadFile(filepath.Join(dir, "msal_token_cache.json"))
		if err != nil || !strings.Contains(string(tok), "REFRESH_SECRET_2") {
			t.Fatalf("expected persisted REFRESH_SECRET_2, got %q err=%v", tok, err)
		}
		return nil
	}
	if err := r.Run(context.Background(), []string{"work", "--", "true"}); err != nil {
		t.Fatalf("verify persisted refresh: %v", err)
	}

	// 5. Wrong passphrase fails immediately without invoking child.
	invoked := false
	r.Prompt = &fakePrompt{secrets: []string{"wrongpass"}}
	r.RunCommand = func(_ context.Context, _ []string, _ []string) error {
		invoked = true
		return nil
	}
	if err := r.Run(context.Background(), []string{"work", "--", "true"}); err == nil || !strings.Contains(err.Error(), "incorrect passphrase") {
		t.Fatalf("expected incorrect passphrase error, got %v", err)
	}
	if invoked {
		t.Fatalf("child must not run on wrong passphrase")
	}
}

func TestUnpackRejectsUnexpectedEntries(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o600, Size: 2})
	_, _ = tw.Write([]byte("hi"))
	_ = tw.Close()

	if err := UnpackDir(buf.Bytes(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "unexpected archive entry") {
		t.Fatalf("expected unexpected archive entry error, got %v", err)
	}
}

func TestBuildChildEnvPreservesExtensionDir(t *testing.T) {
	em1 := envMap(buildChildEnv([]string{"PATH=/usr/bin"}, "/run/azv", "/home/u/.azure/cliextensions"))
	if em1["AZURE_EXTENSION_DIR"] != "/home/u/.azure/cliextensions" {
		t.Fatalf("expected default AZURE_EXTENSION_DIR, got %q", em1["AZURE_EXTENSION_DIR"])
	}

	em2 := envMap(buildChildEnv([]string{"AZURE_EXTENSION_DIR=/custom/ext"}, "/run/azv", "/home/u/.azure/cliextensions"))
	if em2["AZURE_EXTENSION_DIR"] != "/custom/ext" {
		t.Fatalf("expected preserved AZURE_EXTENSION_DIR, got %q", em2["AZURE_EXTENSION_DIR"])
	}
}

func TestCLIUsageAndValidation(t *testing.T) {
	v := &Vault{ConfigDir: t.TempDir()}
	r := &Runner{Vault: v, Stderr: io.Discard}

	if err := r.Run(context.Background(), []string{"--help"}); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	var exitErr *agevault.ExitError
	if err := r.Run(context.Background(), nil); !errors.As(err, &exitErr) || exitErr.Code != 2 {
		t.Fatalf("empty args should exit 2, got %v", err)
	}
	if err := r.Run(context.Background(), []string{"../evil", "--", "true"}); err == nil || !strings.Contains(err.Error(), "invalid profile") {
		t.Fatalf("expected invalid profile error, got %v", err)
	}
}
