package awsv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakePrompt struct {
	lines   []string
	secrets []string
	prompts []string
}

func (f *fakePrompt) ReadLine(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.lines) == 0 {
		return "", fmt.Errorf("unexpected ReadLine(%q)", prompt)
	}
	v := f.lines[0]
	f.lines = f.lines[1:]
	return v, nil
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

type fakeAssumer struct {
	calls int
	err   error
	fn    func(profile RoleProfile, source SourceCredentials, mfa string, now time.Time) (SessionCredentials, error)
}

func (f *fakeAssumer) AssumeRole(_ context.Context, profile RoleProfile, source SourceCredentials, mfa string, now time.Time) (SessionCredentials, error) {
	f.calls++
	if f.err != nil {
		return SessionCredentials{}, f.err
	}
	if f.fn != nil {
		return f.fn(profile, source, mfa, now)
	}
	return SessionCredentials{
		AccessKeyID:     fmt.Sprintf("ASIATEMP%d", f.calls),
		SecretAccessKey: fmt.Sprintf("TEMPSEC%d", f.calls),
		SessionToken:    fmt.Sprintf("TEMPTOK%d", f.calls),
		Expiration:      now.Add(time.Hour).UTC(),
	}, nil
}

func testVault(t *testing.T) *Vault {
	t.Helper()
	dir := t.TempDir()
	return &Vault{
		ConfigDir:        filepath.Join(dir, "config"),
		CacheDir:         filepath.Join(dir, "cache"),
		ScryptWorkFactor: 10, // fast in unit tests
	}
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

func TestAddAndLoadSource(t *testing.T) {
	v := testVault(t)
	var stderr bytes.Buffer

	r := &Runner{
		Vault: v,
		Prompt: &fakePrompt{
			lines:   []string{"AKIASRC123"},
			secrets: []string{"SRCSEC123", "pass1", "pass1"},
		},
		Stderr: &stderr,
	}
	if err := r.Run(context.Background(), []string{"add", "itsdalmo"}); err != nil {
		t.Fatalf("add failed: %v", err)
	}

	info, err := os.Stat(v.SourcePath("itsdalmo"))
	if err != nil {
		t.Fatalf("stat source file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("source file perm = %o, want 0600", got)
	}
	assertNoPlaintextSecrets(t, v.ConfigDir, "AKIASRC123", "SRCSEC123", "pass1")

	creds, err := v.LoadSource("itsdalmo", "pass1")
	if err != nil {
		t.Fatalf("LoadSource: %v", err)
	}
	if creds.AccessKeyID != "AKIASRC123" || creds.SecretAccessKey != "SRCSEC123" || creds.Version != 1 {
		t.Fatalf("unexpected creds: %+v", creds)
	}

	// Refuse overwrite without --force.
	r.Prompt = &fakePrompt{}
	if err := r.Run(context.Background(), []string{"add", "itsdalmo"}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected --force error, got %v", err)
	}

	// Overwrite with --force.
	r.Prompt = &fakePrompt{
		lines:   []string{"AKIAUPDATED"},
		secrets: []string{"SECUPDATED", "pass2", "pass2"},
	}
	if err := r.Run(context.Background(), []string{"add", "--force", "itsdalmo"}); err != nil {
		t.Fatalf("add --force failed: %v", err)
	}
	creds, err = v.LoadSource("itsdalmo", "pass2")
	if err != nil || creds.AccessKeyID != "AKIAUPDATED" {
		t.Fatalf("unexpected updated creds: %+v, err=%v", creds, err)
	}

	// Mismatched passphrase.
	r.Prompt = &fakePrompt{
		lines:   []string{"AKIAX"},
		secrets: []string{"SECX", "a", "b"},
	}
	if err := r.Run(context.Background(), []string{"add", "--force", "itsdalmo"}); err == nil || !strings.Contains(err.Error(), "do not match") {
		t.Fatalf("expected mismatch error, got %v", err)
	}
}

func TestExecCacheLifecycle(t *testing.T) {
	v := testVault(t)
	if err := v.SaveSource("itsdalmo", SourceCredentials{
		AccessKeyID:     "AKIASRC",
		SecretAccessKey: "SRCSEC",
	}, "secret-pass"); err != nil {
		t.Fatalf("SaveSource: %v", err)
	}

	now := time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC)
	profile := RoleProfile{
		Name:            "admin",
		SourceProfile:   "itsdalmo",
		RoleARN:         "arn:aws:iam::123456789012:role/admin",
		MFASerial:       "arn:aws:iam::123456789012:mfa/itsdalmo",
		DurationSeconds: 3600,
		Region:          "us-east-1",
	}
	assumer := &fakeAssumer{}

	var gotArgv []string
	var gotEnv []string
	runOnce := func(p *fakePrompt, args ...string) error {
		gotArgv = nil
		gotEnv = nil
		r := &Runner{
			Vault: v,
			Profiles: func(_ context.Context, name string) (RoleProfile, error) {
				if name != profile.Name {
					return RoleProfile{}, fmt.Errorf("unknown profile %s", name)
				}
				return profile, nil
			},
			Assumer: assumer,
			Prompt:  p,
			Now:     func() time.Time { return now },
			Environ: func() []string {
				return []string{
					"PATH=/usr/bin",
					"AWS_ACCESS_KEY_ID=OLD",
					"AWS_SECRET_ACCESS_KEY=OLD",
					"AWS_SESSION_TOKEN=OLD",
					"AWS_PROFILE=old-profile",
					"AWS_DEFAULT_PROFILE=old-default",
					"AWS_REGION=eu-north-1",
					"AWS_DEFAULT_REGION=eu-west-1",
				}
			},
			Exec: func(argv, env []string) error {
				gotArgv = argv
				gotEnv = env
				return nil
			},
			Stderr: io.Discard,
		}
		return r.Run(context.Background(), args)
	}

	// 1. Cache miss: 1 passphrase prompt + 1 MFA prompt + 1 STS call.
	p1 := &fakePrompt{secrets: []string{"secret-pass", "123456"}}
	if err := runOnce(p1, "admin", "--", "env", "-0"); err != nil {
		t.Fatalf("cache miss run: %v", err)
	}
	if assumer.calls != 1 {
		t.Fatalf("STS calls = %d, want 1", assumer.calls)
	}
	if len(gotArgv) != 2 || gotArgv[0] != "env" || gotArgv[1] != "-0" {
		t.Fatalf("unexpected argv: %v", gotArgv)
	}
	em := envMap(gotEnv)
	if em["AWS_ACCESS_KEY_ID"] != "ASIATEMP1" || em["AWS_SESSION_TOKEN"] != "TEMPTOK1" {
		t.Fatalf("unexpected creds in env: %v", em)
	}
	if em["AWS_REGION"] != "us-east-1" || em["AWS_DEFAULT_REGION"] != "us-east-1" {
		t.Fatalf("unexpected region in env: %v", em)
	}
	if _, ok := em["AWS_PROFILE"]; ok {
		t.Fatalf("AWS_PROFILE should be stripped")
	}
	if _, ok := em["AWS_DEFAULT_PROFILE"]; ok {
		t.Fatalf("AWS_DEFAULT_PROFILE should be stripped")
	}
	assertNoPlaintextSecrets(t, v.CacheDir, "AKIASRC", "SRCSEC", "ASIATEMP1", "TEMPSEC1", "TEMPTOK1")

	// 2. Cache hit: 1 passphrase prompt, 0 MFA prompts, 0 new STS calls.
	p2 := &fakePrompt{secrets: []string{"secret-pass"}}
	if err := runOnce(p2, "admin", "--", "true"); err != nil {
		t.Fatalf("cache hit run: %v", err)
	}
	if assumer.calls != 1 {
		t.Fatalf("expected cache hit (1 STS call), got %d", assumer.calls)
	}
	if envMap(gotEnv)["AWS_ACCESS_KEY_ID"] != "ASIATEMP1" {
		t.Fatalf("expected cached token ASIATEMP1")
	}

	// 3. Wrong passphrase on cache hit fails immediately (0 STS calls).
	p3 := &fakePrompt{secrets: []string{"wrong-pass"}}
	if err := runOnce(p3, "admin", "--", "true"); err == nil {
		t.Fatalf("expected wrong passphrase error")
	}
	if assumer.calls != 1 {
		t.Fatalf("wrong passphrase must not call STS; calls=%d", assumer.calls)
	}

	// 4. Config change invalidates cache.
	profile.DurationSeconds = 7200
	p4 := &fakePrompt{secrets: []string{"secret-pass", "654321"}}
	if err := runOnce(p4, "admin", "--", "true"); err != nil {
		t.Fatalf("config-change refresh: %v", err)
	}
	if assumer.calls != 2 || envMap(gotEnv)["AWS_ACCESS_KEY_ID"] != "ASIATEMP2" {
		t.Fatalf("expected refresh on config change; calls=%d, env=%v", assumer.calls, envMap(gotEnv))
	}

	// 5. Expiry within 5-minute buffer triggers refresh.
	now = now.Add(56 * time.Minute)
	p5 := &fakePrompt{secrets: []string{"secret-pass", "111222"}}
	if err := runOnce(p5, "admin", "--", "true"); err != nil {
		t.Fatalf("expired refresh: %v", err)
	}
	if assumer.calls != 3 || envMap(gotEnv)["AWS_ACCESS_KEY_ID"] != "ASIATEMP3" {
		t.Fatalf("expected refresh near expiry; calls=%d", assumer.calls)
	}

	// 6. STS failure fails cleanly without invoking Exec.
	now = now.Add(2 * time.Hour)
	assumer.err = errors.New("AccessDenied")
	p6 := &fakePrompt{secrets: []string{"secret-pass", "000000"}}
	if err := runOnce(p6, "admin", "--", "true"); err == nil {
		t.Fatalf("expected STS error")
	}
	if gotArgv != nil {
		t.Fatalf("Exec must not run on STS error")
	}
}

func TestSTSAssumerAndSharedConfigEndToEnd(t *testing.T) {
	var calls atomic.Int32
	var gotForm url.Values
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(body))
		gotAuth = r.Header.Get("Authorization")
		exp := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleResult>
    <Credentials>
      <AccessKeyId>ASIAE2E</AccessKeyId>
      <SecretAccessKey>SECE2E</SecretAccessKey>
      <SessionToken>TOKE2E</SessionToken>
      <Expiration>%s</Expiration>
    </Credentials>
    <AssumedRoleUser>
      <AssumedRoleId>AROA:sess</AssumedRoleId>
      <Arn>arn:aws:sts::123456789012:assumed-role/admin/my-sess</Arn>
    </AssumedRoleUser>
  </AssumeRoleResult>
  <ResponseMetadata><RequestId>req-1</RequestId></ResponseMetadata>
</AssumeRoleResponse>`, exp)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config")
	cfgData := `[profile itsdalmo]
region = eu-west-1

[profile admin]
source_profile = itsdalmo
role_arn = arn:aws:iam::123456789012:role/admin
mfa_serial = arn:aws:iam::123456789012:mfa/itsdalmo
duration_seconds = 3600
external_id = ext-1
role_session_name = my-sess
region = us-east-1

[profile no-region]
source_profile = itsdalmo
role_arn = arn:aws:iam::123456789012:role/readonly
`
	if err := os.WriteFile(cfgPath, []byte(cfgData), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate running inside another AWS session with stale ambient vars.
	t.Setenv("HOME", tmp)
	t.Setenv("AWS_CONFIG_FILE", cfgPath)
	t.Setenv("AWS_ENDPOINT_URL_STS", srv.URL)
	t.Setenv("AWS_PROFILE", "nonexistent-ambient-profile")
	t.Setenv("AWS_DEFAULT_PROFILE", "nonexistent-ambient-profile")
	t.Setenv("AWS_ACCESS_KEY_ID", "STALEKEY")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "STALESEC")
	t.Setenv("AWS_SESSION_TOKEN", "STALETOK")
	t.Setenv("AWS_DEFAULT_REGION", "eu-west-1")

	v := &Vault{
		ConfigDir:        filepath.Join(tmp, ".config", "awsv"),
		CacheDir:         filepath.Join(tmp, ".cache", "awsv"),
		ScryptWorkFactor: 10,
	}
	if err := v.SaveSource("itsdalmo", SourceCredentials{
		AccessKeyID:     "AKIASRC123",
		SecretAccessKey: "SRCSEC123",
	}, "pass"); err != nil {
		t.Fatal(err)
	}

	var gotEnv []string
	r := &Runner{
		Vault:    v,
		Profiles: LoadRoleProfile,
		Assumer:  STSAssumer{},
		Prompt:   &fakePrompt{secrets: []string{"pass", "999888"}},
		Exec: func(_ []string, env []string) error {
			gotEnv = env
			return nil
		},
		Stderr: io.Discard,
	}
	if err := r.Run(context.Background(), []string{"admin", "--", "true"}); err != nil {
		t.Fatalf("end-to-end Run failed: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("STS calls = %d, want 1", calls.Load())
	}
	if gotForm.Get("RoleArn") != "arn:aws:iam::123456789012:role/admin" ||
		gotForm.Get("TokenCode") != "999888" ||
		gotForm.Get("DurationSeconds") != "3600" ||
		gotForm.Get("ExternalId") != "ext-1" ||
		gotForm.Get("RoleSessionName") != "my-sess" {
		t.Fatalf("unexpected STS form params: %v", gotForm)
	}
	if !strings.Contains(gotAuth, "AKIASRC123") {
		t.Fatalf("expected SigV4 signed with AKIASRC123, got %q", gotAuth)
	}
	em := envMap(gotEnv)
	if em["AWS_ACCESS_KEY_ID"] != "ASIAE2E" || em["AWS_REGION"] != "us-east-1" || em["AWS_DEFAULT_REGION"] != "us-east-1" {
		t.Fatalf("unexpected child env: %v", em)
	}
	if _, err := os.Stat(filepath.Join(tmp, ".aws", "cli", "cache")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no ~/.aws/cli/cache directory, stat err=%v", err)
	}
	assertNoPlaintextSecrets(t, tmp, "AKIASRC123", "SRCSEC123", "ASIAE2E", "SECE2E", "TOKE2E")

	// Profile without region preserves AWS_DEFAULT_REGION.
	r.Prompt = &fakePrompt{secrets: []string{"pass"}}
	if err := r.Run(context.Background(), []string{"no-region", "--", "true"}); err != nil {
		t.Fatalf("no-region Run failed: %v", err)
	}
	em2 := envMap(gotEnv)
	if em2["AWS_DEFAULT_REGION"] != "eu-west-1" {
		t.Fatalf("expected preserved AWS_DEFAULT_REGION=eu-west-1, got %q", em2["AWS_DEFAULT_REGION"])
	}

	// Non-role profile rejected cleanly.
	if err := r.Run(context.Background(), []string{"itsdalmo", "--", "true"}); err == nil || !strings.Contains(err.Error(), "no role_arn") {
		t.Fatalf("expected no role_arn error, got %v", err)
	}
}

func TestCLIUsageAndValidation(t *testing.T) {
	v := testVault(t)
	var stderr bytes.Buffer
	r := &Runner{
		Vault:    v,
		Profiles: LoadRoleProfile,
		Stderr:   &stderr,
	}

	if err := r.Run(context.Background(), []string{"--help"}); err != nil {
		t.Fatalf("--help should succeed, got %v", err)
	}

	var exitErr *ExitError
	if err := r.Run(context.Background(), nil); !errors.As(err, &exitErr) || exitErr.Code != 2 {
		t.Fatalf("empty args should exit 2, got %v", err)
	}

	if err := r.Run(context.Background(), []string{"../escape", "--", "true"}); err == nil || !strings.Contains(err.Error(), "invalid profile") {
		t.Fatalf("expected invalid profile error, got %v", err)
	}
}
