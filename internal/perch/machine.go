package perch

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const claudeInstallerURL = "https://claude.ai/install.sh"

// OfficialInstaller installs Claude Code with Anthropic's native installer,
// which takes the version as its first argument and installs into
// ~/.local/bin.
type OfficialInstaller struct {
	ScriptURL string
}

func (i *OfficialInstaller) InstallClaudeCode(ctx context.Context, version string) error {
	url := i.ScriptURL
	if url == "" {
		url = claudeInstallerURL
	}
	script, err := fetchInstaller(ctx, url)
	if err != nil {
		return err
	}
	cmd := processCommand(ctx, "bash", "-s", "--", version)
	cmd.Env = installerEnvironment()
	cmd.Stdin = bytes.NewReader(script)
	output := &limitedBuffer{limit: 16 << 10}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Claude Code installer failed: %w: %s", err, strings.TrimSpace(output.String()))
	}
	return nil
}

func fetchInstaller(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download the Claude Code installer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download the Claude Code installer: GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// installerEnvironment is the scratch environment plus proxy settings, which
// the installer needs to download the binary on networks that require them.
func installerEnvironment() []string {
	env := scratchEnvironment()
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
