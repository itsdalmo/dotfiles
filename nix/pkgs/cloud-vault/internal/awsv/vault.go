package awsv

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/itsdalmo/dotfiles/cloud-vault/internal/agevault"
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
	ConfigDir        string
	CacheDir         string
	ScryptWorkFactor int // 0 uses age's default (18).
}

// DefaultVault returns a Vault rooted at XDG_CONFIG_HOME/awsv and XDG_CACHE_HOME/awsv.
func DefaultVault() (*Vault, error) {
	configDir, err := agevault.XDGDir("XDG_CONFIG_HOME", ".config", "awsv")
	if err != nil {
		return nil, err
	}
	cacheDir, err := agevault.XDGDir("XDG_CACHE_HOME", ".cache", "awsv")
	if err != nil {
		return nil, err
	}
	return &Vault{
		ConfigDir: configDir,
		CacheDir:  cacheDir,
	}, nil
}

func (v *Vault) SourcePath(sourceProfile string) string {
	return filepath.Join(v.ConfigDir, sourceProfile+".json.age")
}

func (v *Vault) CachePath(profile string) string {
	return filepath.Join(v.CacheDir, profile+".json.age")
}

func (v *Vault) MetaPath(profile string) string {
	return filepath.Join(v.CacheDir, profile+".meta")
}

// SaveSource encrypts and atomically writes static IAM credentials.
func (v *Vault) SaveSource(sourceProfile string, creds SourceCredentials, passphrase string) error {
	if err := agevault.ValidateName(sourceProfile, "source_profile"); err != nil {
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
	ciphertext, err := agevault.Encrypt(plain, passphrase, v.ScryptWorkFactor)
	clear(plain)
	if err != nil {
		return fmt.Errorf("encrypt source credentials: %w", err)
	}
	return agevault.WriteFileAtomic(v.SourcePath(sourceProfile), ciphertext)
}

// LoadSource decrypts and parses static IAM credentials for sourceProfile.
func (v *Vault) LoadSource(sourceProfile, passphrase string) (SourceCredentials, error) {
	if err := agevault.ValidateName(sourceProfile, "source_profile"); err != nil {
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
	plain, err := agevault.Decrypt(ciphertext, passphrase)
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
func (v *Vault) LoadSession(profile, passphrase string, now time.Time) (SessionCredentials, bool, error) {
	path := v.CachePath(profile)
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SessionCredentials{}, false, nil
		}
		return SessionCredentials{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	plain, err := agevault.Decrypt(ciphertext, passphrase)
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
	ciphertext, err := agevault.Encrypt(plain, passphrase, v.ScryptWorkFactor)
	clear(plain)
	if err != nil {
		return fmt.Errorf("encrypt session credentials: %w", err)
	}
	if err := agevault.WriteFileAtomic(v.CachePath(profile), ciphertext); err != nil {
		return err
	}
	meta := fmt.Sprintf("%d %s\n", creds.Expiration.Unix(), configHash)
	return agevault.WriteFileAtomic(v.MetaPath(profile), []byte(meta))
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
