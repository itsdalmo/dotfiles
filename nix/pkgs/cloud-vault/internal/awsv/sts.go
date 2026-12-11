package awsv

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/itsdalmo/dotfiles/cloud-vault/internal/agevault"
)

// RoleProfile describes the AWS CLI role settings loaded from ~/.aws/config.
type RoleProfile struct {
	Name            string
	SourceProfile   string
	RoleARN         string
	MFASerial       string
	ExternalID      string
	RoleSessionName string
	DurationSeconds int32
	Region          string
}

// ProfileLoader resolves role configuration for a profile name.
type ProfileLoader func(ctx context.Context, profile string) (RoleProfile, error)

// LoadRoleProfile loads role settings from AWS shared config (~/.aws/config or AWS_CONFIG_FILE).
func LoadRoleProfile(_ context.Context, profile string) (RoleProfile, error) {
	if err := agevault.ValidateName(profile, "profile"); err != nil {
		return RoleProfile{}, err
	}
	cfgPath := os.Getenv("AWS_CONFIG_FILE")
	if cfgPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return RoleProfile{}, fmt.Errorf("resolve home directory: %w", err)
		}
		cfgPath = filepath.Join(home, ".aws", "config")
	}

	vals, found, err := parseSharedConfigProfile(cfgPath, profile)
	if err != nil {
		return RoleProfile{}, err
	}
	if !found {
		return RoleProfile{}, fmt.Errorf("profile %q not found in %s", profile, cfgPath)
	}

	roleARN := vals["role_arn"]
	if roleARN == "" {
		return RoleProfile{}, fmt.Errorf("%q has no role_arn configured; select a role profile", profile)
	}
	sourceProfile := vals["source_profile"]
	if sourceProfile == "" {
		return RoleProfile{}, fmt.Errorf("%q has no source_profile configured", profile)
	}
	if err := agevault.ValidateName(sourceProfile, "source_profile"); err != nil {
		return RoleProfile{}, err
	}

	rp := RoleProfile{
		Name:            profile,
		SourceProfile:   sourceProfile,
		RoleARN:         roleARN,
		MFASerial:       vals["mfa_serial"],
		ExternalID:      vals["external_id"],
		RoleSessionName: vals["role_session_name"],
		Region:          vals["region"],
	}
	if dur := vals["duration_seconds"]; dur != "" {
		secs, err := strconv.ParseInt(dur, 10, 32)
		if err != nil || secs <= 0 {
			return RoleProfile{}, fmt.Errorf("invalid duration_seconds %q in profile %q", dur, profile)
		}
		rp.DurationSeconds = int32(secs)
	}
	return rp, nil
}

func parseSharedConfigProfile(path, target string) (map[string]string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("open AWS config %s: %w", path, err)
	}
	defer f.Close()

	vals := make(map[string]string)
	var inTarget, found bool
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section := strings.TrimSpace(line[1 : len(line)-1])
			var name string
			if section == "default" {
				name = "default"
			} else if rest, ok := strings.CutPrefix(section, "profile"); ok && len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
				name = strings.TrimSpace(rest)
			}
			inTarget = name != "" && name == target
			if inTarget {
				found = true
			}
			continue
		}
		if !inTarget {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		vals[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(val)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, fmt.Errorf("read AWS config %s: %w", path, err)
	}
	return vals, found, nil
}

// Assumer exchanges static source credentials for temporary role credentials.
type Assumer interface {
	AssumeRole(ctx context.Context, profile RoleProfile, source SourceCredentials, mfaCode string, now time.Time) (SessionCredentials, error)
}

// STSAssumer calls AWS STS AssumeRole using aws-sdk-go-v2.
type STSAssumer struct{}

// AssumeRole assumes profile.RoleARN using source credentials and an optional MFA code.
func (STSAssumer) AssumeRole(ctx context.Context, profile RoleProfile, source SourceCredentials, mfaCode string, now time.Time) (SessionCredentials, error) {
	region := profile.Region
	if region == "" {
		region = os.Getenv("AWS_REGION")
	}
	if region == "" {
		region = os.Getenv("AWS_DEFAULT_REGION")
	}
	if region == "" {
		region = "us-east-1"
	}

	cfg := aws.Config{
		Region: region,
		Credentials: credentials.NewStaticCredentialsProvider(
			source.AccessKeyID,
			source.SecretAccessKey,
			"",
		),
	}
	if ep := os.Getenv("AWS_ENDPOINT_URL_STS"); ep != "" {
		cfg.BaseEndpoint = aws.String(ep)
	} else if ep := os.Getenv("AWS_ENDPOINT_URL"); ep != "" {
		cfg.BaseEndpoint = aws.String(ep)
	}

	sessionName := profile.RoleSessionName
	if sessionName == "" {
		sessionName = fmt.Sprintf("awsv-%d", now.Unix())
	}

	input := &sts.AssumeRoleInput{
		RoleArn:         aws.String(profile.RoleARN),
		RoleSessionName: aws.String(sessionName),
	}
	if profile.DurationSeconds > 0 {
		input.DurationSeconds = aws.Int32(profile.DurationSeconds)
	}
	if profile.ExternalID != "" {
		input.ExternalId = aws.String(profile.ExternalID)
	}
	if profile.MFASerial != "" {
		input.SerialNumber = aws.String(profile.MFASerial)
		input.TokenCode = aws.String(mfaCode)
	}

	client := sts.NewFromConfig(cfg)
	out, err := client.AssumeRole(ctx, input)
	if err != nil {
		return SessionCredentials{}, fmt.Errorf("sts assume-role: %w", err)
	}
	if out.Credentials == nil ||
		aws.ToString(out.Credentials.AccessKeyId) == "" ||
		aws.ToString(out.Credentials.SecretAccessKey) == "" ||
		aws.ToString(out.Credentials.SessionToken) == "" ||
		out.Credentials.Expiration == nil {
		return SessionCredentials{}, fmt.Errorf("sts assume-role returned incomplete credentials")
	}

	return SessionCredentials{
		AccessKeyID:     aws.ToString(out.Credentials.AccessKeyId),
		SecretAccessKey: aws.ToString(out.Credentials.SecretAccessKey),
		SessionToken:    aws.ToString(out.Credentials.SessionToken),
		Expiration:      out.Credentials.Expiration.UTC(),
	}, nil
}
