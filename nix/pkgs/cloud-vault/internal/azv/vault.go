package azv

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/itsdalmo/dotfiles/cloud-vault/internal/agevault"
)

// trackedFiles are the auth and profile files preserved across azv runs.
// Ephemeral files (lockfiles, msal_http_cache.bin, commandIndex.json, logs,
// extensions) are intentionally excluded.
var trackedFiles = []string{
	"msal_token_cache.json",
	"azureProfile.json",
	"service_principal_entries.json",
	"config",
	"clouds.config",
}

var sensitiveFiles = []string{
	"msal_token_cache.json",
	"service_principal_entries.json",
}

// Vault manages age-encrypted Azure CLI config archives per profile.
type Vault struct {
	ConfigDir        string
	TempRoot         string // Optional override for temp dir parent (defaults to XDG_RUNTIME_DIR or os.TempDir).
	ScryptWorkFactor int    // 0 uses age's default (18).
}

// DefaultVault returns a Vault rooted at XDG_CONFIG_HOME/azv.
func DefaultVault() (*Vault, error) {
	configDir, err := agevault.XDGDir("XDG_CONFIG_HOME", ".config", "azv")
	if err != nil {
		return nil, err
	}
	return &Vault{
		ConfigDir: configDir,
	}, nil
}

// ArchivePath returns the path to the encrypted profile archive.
func (v *Vault) ArchivePath(profile string) string {
	return filepath.Join(v.ConfigDir, profile+".tar.age")
}

// Exists reports whether an encrypted archive already exists for profile.
func (v *Vault) Exists(profile string) (bool, error) {
	if err := agevault.ValidateName(profile, "profile"); err != nil {
		return false, err
	}
	_, err := os.Stat(v.ArchivePath(profile))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// DecryptArchive decrypts and returns the raw tar bytes for profile.
func (v *Vault) DecryptArchive(profile, passphrase string) ([]byte, error) {
	if err := agevault.ValidateName(profile, "profile"); err != nil {
		return nil, err
	}
	path := v.ArchivePath(profile)
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	plain, err := agevault.Decrypt(ciphertext, passphrase)
	if err != nil {
		return nil, fmt.Errorf("decrypt %s: %w", path, err)
	}
	return plain, nil
}

// EncryptArchive encrypts tarBytes and atomically writes them for profile.
func (v *Vault) EncryptArchive(profile string, tarBytes []byte, passphrase string) error {
	if err := agevault.ValidateName(profile, "profile"); err != nil {
		return err
	}
	ciphertext, err := agevault.Encrypt(tarBytes, passphrase, v.ScryptWorkFactor)
	if err != nil {
		return fmt.Errorf("encrypt archive: %w", err)
	}
	return agevault.WriteFileAtomic(v.ArchivePath(profile), ciphertext)
}

// CreateSessionDir creates a private 0700 temp directory for AZURE_CONFIG_DIR,
// preferring XDG_RUNTIME_DIR (RAM-backed tmpfs on Linux).
func (v *Vault) CreateSessionDir() (string, error) {
	root := v.TempRoot
	if root == "" {
		if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
			if info, err := os.Stat(runtimeDir); err == nil && info.IsDir() {
				root = runtimeDir
			}
		}
	}
	dir, err := os.MkdirTemp(root, "azv-*")
	if err != nil {
		return "", fmt.Errorf("create temp session dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("chmod temp session dir: %w", err)
	}
	return dir, nil
}

// PackDir deterministically archives trackedFiles present in dir.
func PackDir(dir string) ([]byte, int, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	count := 0
	for _, name := range trackedFiles {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, fmt.Errorf("stat %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, 0, fmt.Errorf("read %s: %w", path, err)
		}
		hdr := &tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o600,
			Size:     int64(len(data)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			clear(data)
			return nil, 0, fmt.Errorf("write tar header %s: %w", name, err)
		}
		_, writeErr := tw.Write(data)
		clear(data)
		if writeErr != nil {
			return nil, 0, fmt.Errorf("write tar body %s: %w", name, writeErr)
		}
		count++
	}
	if err := tw.Close(); err != nil {
		return nil, 0, fmt.Errorf("close tar archive: %w", err)
	}
	return buf.Bytes(), count, nil
}

// UnpackDir extracts tracked regular files from tarBytes into dir with 0600 permissions.
func UnpackDir(tarBytes []byte, dir string) error {
	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg || !slices.Contains(trackedFiles, hdr.Name) {
			return fmt.Errorf("unexpected archive entry: %q", hdr.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return fmt.Errorf("read tar entry %s: %w", hdr.Name, err)
		}
		dst := filepath.Join(dir, hdr.Name)
		writeErr := os.WriteFile(dst, data, 0o600)
		clear(data)
		if writeErr != nil {
			return fmt.Errorf("write %s: %w", dst, writeErr)
		}
	}
}

// CleanupSessionDir overwrites sensitive files with zeroes (best effort) and
// removes the temporary session directory.
func CleanupSessionDir(dir string) {
	for _, name := range sensitiveFiles {
		scrubFile(filepath.Join(dir, name))
	}
	_ = os.RemoveAll(dir)
}

func scrubFile(path string) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= 0 {
		return
	}
	zeros := make([]byte, info.Size())
	_, _ = f.WriteAt(zeros, 0)
}
