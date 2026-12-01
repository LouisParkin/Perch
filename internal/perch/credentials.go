package perch

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

const anthropicAPI = "https://api.anthropic.com"

// verifyCredentials checks the configured Cloud credentials with a free
// metadata request, never a model call.
func verifyCredentials(ctx context.Context, config machineConfig, options Options) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch config.Cloud.Auth {
	case "api-key":
		base := anthropicAPI
		if options.AnthropicURL != "" {
			base = options.AnthropicURL
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/v1/models", nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("x-api-key", os.Getenv(config.Cloud.APIKeyEnv))
		req.Header.Set("anthropic-version", "2023-06-01")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("check the Anthropic API key from %s: %w", config.Cloud.APIKeyEnv, err)
		}
		resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
			return fmt.Sprintf("Anthropic API key from %s: accepted", config.Cloud.APIKeyEnv), nil
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			return "", fmt.Errorf("Anthropic rejected the API key from %s (%s)", config.Cloud.APIKeyEnv, resp.Status)
		default:
			return "", fmt.Errorf("check the Anthropic API key from %s: unexpected %s", config.Cloud.APIKeyEnv, resp.Status)
		}
	case "bedrock":
		return verifyBedrock(ctx, config.Cloud.Profile, config.Cloud.Region, options.STSURL)
	default:
		return "", fmt.Errorf("unsupported Cloud authentication method %q", config.Cloud.Auth)
	}
}

// verifyBedrock authenticates the profile with STS GetCallerIdentity, which
// needs no permissions. It resolves credentials and region the way a Run's
// isolated child does: the named profile in ~/.aws, never ambient AWS_*
// variables or endpoint overrides.
func verifyBedrock(ctx context.Context, profile, region, endpoint string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	configFiles := []string{filepath.Join(home, ".aws", "config")}
	credentialFiles := []string{filepath.Join(home, ".aws", "credentials")}
	if region == "" {
		shared, err := awsconfig.LoadSharedConfigProfile(ctx, profile, func(o *awsconfig.LoadSharedConfigOptions) {
			o.ConfigFiles, o.CredentialsFiles = configFiles, credentialFiles
		})
		if err != nil {
			return "", fmt.Errorf("read Bedrock profile %s: %w", profile, err)
		}
		region = shared.Region
	}
	if region == "" {
		return "", fmt.Errorf("Bedrock profile %s has no region; set cloud.region", profile)
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithSharedConfigProfile(profile), awsconfig.WithRegion(region),
		awsconfig.WithSharedConfigFiles(configFiles), awsconfig.WithSharedCredentialsFiles(credentialFiles))
	if err != nil {
		return "", fmt.Errorf("load Bedrock profile %s: %w", profile, err)
	}
	if endpoint == "" {
		endpoint = "https://sts." + region + ".amazonaws.com"
	}
	client := sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = &endpoint })
	if _, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}); err != nil {
		return "", fmt.Errorf("AWS did not authenticate Bedrock profile %s in %s: %w", profile, region, err)
	}
	return fmt.Sprintf("Bedrock profile %s in %s: authenticated", profile, region), nil
}
