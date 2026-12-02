package perch

import (
	"context"
	"fmt"
	"net/http"
	"os"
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
		return verifyBedrock(ctx, config.frontier())
	default:
		return "", fmt.Errorf("unsupported Cloud authentication method %q", config.Cloud.Auth)
	}
}

// bedrockCheckCommand is the hidden subcommand that authenticates a Bedrock
// profile from inside a Run-shaped environment.
const bedrockCheckCommand = "__perch-check-bedrock"

// verifyBedrock authenticates the slot's profile with STS GetCallerIdentity,
// which needs no permissions. The check runs in a child perch process whose
// environment is built by cloudEnvironment, exactly as for a Run's Claude Code
// child (ADR-0003), so credential resolution, credential_process and SSO
// helpers see what a Run sees, and ambient AWS_* settings in Perch's own
// environment cannot make it pass.
func verifyBedrock(ctx context.Context, slot CloudSlotConfig) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	config, err := os.MkdirTemp("", "perch-bedrock-check-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(config)
	env, err := cloudEnvironment(StageRequest{ConfigDirectory: config, Cloud: slot})
	if err != nil {
		return "", err
	}
	profile := slot.Profile
	cmd := processCommand(ctx, executable, bedrockCheckCommand)
	cmd.Env = env
	stdout, stderr := &limitedBuffer{limit: 4 << 10}, &limitedBuffer{limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimPrefix(strings.TrimSpace(stderr.String()), "perch: ")
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("AWS did not authenticate Bedrock profile %s: %s", profile, detail)
	}
	resolved, ok := strings.CutPrefix(strings.TrimSpace(stdout.String()), "authenticated ")
	if !ok {
		return "", fmt.Errorf("Bedrock credential check for profile %s gave no result", profile)
	}
	return fmt.Sprintf("Bedrock profile %s in %s: authenticated", profile, resolved), nil
}

// checkBedrockHere runs inside the child started by verifyBedrock and reads
// the profile and region only from its scratch environment.
func checkBedrockHere(ctx context.Context) error {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return fmt.Errorf("load profile: %w", err)
	}
	if cfg.Region == "" {
		return fmt.Errorf("the profile has no region; set cloud.region")
	}
	if _, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(os.Stdout, "authenticated %s\n", cfg.Region)
	return err
}
