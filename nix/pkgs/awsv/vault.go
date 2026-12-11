package awsv

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
)

const minSessionRemaining = 5 * time.Minute

// SourceCredentials holds long-lived IAM user keys. The Version field keeps the
// JSON format compatible with credential_process and `aws-vault export --format=json`.
type SourceCredentials struct {
	Version         int    `json:"Version"`
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
}

// SessionCredentials holds temporary STS credentials for a role profile.
type SessionCredentials struct {
	AccessKeyID     string    `json:"AccessKeyId"`
	SecretAccessKey string    `json:"SecretAccessKey"`
	SessionToken    string    `json:"SessionToken"`
	Expiration      time.Time `json:"Expiration"`
}

// Vault manages age-encrypted static source credentials and cached role sessions.
type Vault struct {
	ConfigDir       string
	CacheDir        string
	ScryptWorkFactor int // 0 uses age's default (18).
}

// DefaultVault returns a Vault rooted at XDG_CONFIG_HOME/awsv and XDG_CACHE_HOME/awsv.
func DefaultVault() (*Vault, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory: %w", err)
	}
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		configHome = filepath.Join(home, ".config")
	}
	cacheHome := os.Getenv("XDG_CACHE_HOME")
	if cacheHome == "" {
		cacheHome = filepath.Join(home, ".cache")
	}
	return &Vault{
		ConfigDir: filepath.Join(configHome, "awsv"),
		CacheDir:  filepath.Join(cacheHome, "awsv"),
	}, nil
}

// SourcePath returns the path to the encrypted static credentials file.
func (v *Vault) SourcePath(sourceProfile string) string {
	return filepath.Join(v.ConfigDir, sourceProfile+".json.age")
}

// CachePath returns the path to the encrypted role session file.
func (v *Vault) CachePath(profile string) string {
	return filepath.Join(v.CacheDir, profile+".json.age")
}

// MetaPath returns the path to the non-secret cache metadata file.
func (v *Vault) MetaPath(profile string) string {
	return filepath.Join(v.CacheDir, profile+".meta")
}

// SaveSource encrypts and atomically writes static IAM credentials.
func (v *Vault) SaveSource(sourceProfile string, creds SourceCredentials, passphrase string) error {
	if err := validateName(sourceProfile, "source_profile"); err != nil {
		return err
	}
	if creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		return errors.New("access key ID and secret access key are required")
	}
	if creds.Version == 0 {
		creds.Version = 1
	}
	plain, err := json.Marshal(creds)
	if err != nil {
		return fmt.Errorf("marshal source credentials: %w", err)
	}
	plain = append(plain, '\n')
	ciphertext, err := v.encrypt(plain, passphrase)
	clear(plain)
	if err != nil {
		return fmt.Errorf("encrypt source credentials: %w", err)
	}
	return writeFileAtomic(v.SourcePath(sourceProfile), ciphertext)
}

// LoadSource decrypts and parses static IAM credentials for sourceProfile.
func (v *Vault) LoadSource(sourceProfile, passphrase string) (SourceCredentials, error) {
	if err := validateName(sourceProfile, "source_profile"); err != nil {
		return SourceCredentials{}, err
	}
	path := v.SourcePath(sourceProfile)
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SourceCredentials{}, fmt.Errorf("missing credentials file: %s", path)
		}
		return SourceCredentials{}, fmt.Errorf("read %s: %w", path, err)
	}
	plain, err := decrypt(ciphertext, passphrase)
	if err != nil {
		return SourceCredentials{}, fmt.Errorf("decrypt %s: %w", path, err)
	}
	defer clear(plain)

	var creds SourceCredentials
	if err := json.Unmarshal(plain, &creds); err != nil {
		return SourceCredentials{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
		return SourceCredentials{}, fmt.Errorf("%s is missing AccessKeyId or SecretAccessKey", path)
	}
	return creds, nil
}

// HasValidCache reports whether the non-secret cache metadata indicates an
// unexpired cached session matching configHash.
func (v *Vault) HasValidCache(profile, configHash string, now time.Time) bool {
	if _, err := os.Stat(v.CachePath(profile)); err != nil {
		return false
	}
	data, err := os.ReadFile(v.MetaPath(profile))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 || fields[1] != configHash {
		return false
	}
	expUnix, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return false
	}
	return time.Unix(expUnix, 0).Sub(now) > minSessionRemaining
}

// LoadSession decrypts a cached role session and verifies it has not expired.
// Returns (creds, true, nil) on a usable hit, (zero, false, nil) if the
// decrypted session is expired or corrupt, and a non-nil error if decryption
// itself fails (e.g. wrong passphrase).
func (v *Vault) LoadSession(profile, passphrase string, now time.Time) (SessionCredentials, bool, error) {
	path := v.CachePath(profile)
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SessionCredentials{}, false, nil
		}
		return SessionCredentials{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	plain, err := decrypt(ciphertext, passphrase)
	if err != nil {
		return SessionCredentials{}, false, fmt.Errorf("decrypt %s: %w", path, err)
	}
	defer clear(plain)

	var creds SessionCredentials
	if err := json.Unmarshal(plain, &creds); err != nil {
		return SessionCredentials{}, false, nil
	}
	if creds.AccessKeyID == "" || creds.SecretAccessKey == "" || creds.SessionToken == "" {
		return SessionCredentials{}, false, nil
	}
	if creds.Expiration.Sub(now) <= minSessionRemaining {
		return SessionCredentials{}, false, nil
	}
	return creds, true, nil
}

// SaveSession encrypts the temporary role credentials and atomically updates
// the cache file followed by the metadata file.
func (v *Vault) SaveSession(profile, configHash string, creds SessionCredentials, passphrase string) error {
	plain, err := json.Marshal(creds)
	if err != nil {
		return fmt.Errorf("marshal session credentials: %w", err)
	}
	plain = append(plain, '\n')
	ciphertext, err := v.encrypt(plain, passphrase)
	clear(plain)
	if err != nil {
		return fmt.Errorf("encrypt session credentials: %w", err)
	}
	if err := writeFileAtomic(v.CachePath(profile), ciphertext); err != nil {
		return err
	}
	meta := fmt.Sprintf("%d %s\n", creds.Expiration.Unix(), configHash)
	return writeFileAtomic(v.MetaPath(profile), []byte(meta))
}

func (v *Vault) encrypt(plaintext []byte, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, errors.New("passphrase must not be empty")
	}
	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, err
	}
	if v.ScryptWorkFactor > 0 {
		recipient.SetWorkFactor(v.ScryptWorkFactor)
	}
	var out bytes.Buffer
	w, err := age.Encrypt(&out, recipient)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decrypt(ciphertext []byte, passphrase string) ([]byte, error) {
	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(ciphertext), identity)
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if errors.As(err, &noMatch) {
			return nil, errors.New("incorrect passphrase")
		}
		return nil, err
	}
	return io.ReadAll(r)
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpName, path, err)
	}
	cleanup = false
	return nil
}

func hashProfile(p RoleProfile) string {
	var duration string
	if p.DurationSeconds > 0 {
		duration = strconv.FormatInt(int64(p.DurationSeconds), 10)
	}
	h := sha256.New()
	for _, field := range []string{
		p.SourceProfile,
		p.RoleARN,
		p.MFASerial,
		p.ExternalID,
		p.RoleSessionName,
		duration,
	} {
		h.Write([]byte(field))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validateName(name, label string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid %s name: %q", label, name)
	}
	return nil
}
