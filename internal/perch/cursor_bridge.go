package perch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// BridgeRelease pins the Cursor SDK bridge the way ColibriRelease pins
// colibri: a mirror URL prefix, a release tag, and per-platform archive
// SHA256 digests (ADR-0001). ensureBridge downloads and fail-closes when
// the archive digest is not Assets[platform].
type BridgeRelease struct {
	URL    string
	Tag    string
	Assets map[string]string
}

// bridgeRepository is the GitHub owner/name of the release Perch downloads.
// The LouisParkin/sdk-bridge mirror is not published yet (ADR-0001/0006);
// until it is, this is upstream cursor/sdk-bridge.
const bridgeRepository = "cursor/sdk-bridge"

// pinnedBridge is the exact bridge release Perch accepts. Digests match
// upstream cursor/sdk-bridge v1.5.5 SHA256SUMS (unchanged bytes).
var pinnedBridge = BridgeRelease{
	URL: "https://github.com/cursor/sdk-bridge/releases/download",
	Tag: "v1.5.5",
	Assets: map[string]string{
		"linux-x64":    "585bb7988b44998d5f17a4aa74e7fb82ecced99da0bf3d462faae15d922d3620",
		"linux-arm64":  "138f6a8856dc25311203527ab83f1575654b1c49fa1acb1fdda61b8b213ac8b6",
		"darwin-x64":   "3843248aff6dac0331bdce4d139c77a5fb5dda553c811a99701f51446b77030e",
		"darwin-arm64": "6894a4264f66ffb4828e5f713489f5535f9b9aa92c05f92a423da295dd31bf17",
		"win32-x64":    "9278887a3ecff29e613ca46fde9f0f38fc0c5ce584f7586771f306383431ade2",
	},
}

const (
	bridgeReadyPrefix      = "cursor-sdk-bridge ready "
	bridgeProtocolVersion  = "sdk.v1"
	bridgeReadySchema      = 1
	bridgeCapabilityCreate = "agent.create"
)

// bridgePlatform is the archive name the bridge release uses for this GOOS/GOARCH.
func bridgePlatform() string {
	switch runtime.GOOS {
	case "linux":
		switch runtime.GOARCH {
		case "amd64":
			return "linux-x64"
		case "arm64":
			return "linux-arm64"
		}
	case "darwin":
		switch runtime.GOARCH {
		case "amd64":
			return "darwin-x64"
		case "arm64":
			return "darwin-arm64"
		}
	case "windows":
		if runtime.GOARCH == "amd64" {
			return "win32-x64"
		}
	}
	return ""
}

// verifyBridgeArchiveSHA256 fail-closes when path's SHA256 is not the pin for
// platform. An empty pin digest is also a failure.
func verifyBridgeArchiveSHA256(path string, pin BridgeRelease, platform string) error {
	want := pin.Assets[platform]
	if want == "" || !hexSHA256.MatchString(want) {
		return fmt.Errorf("cursor-sdk-bridge %s has no SHA256 pin for %s", pin.Tag, platform)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open bridge archive: %w", err)
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return fmt.Errorf("hash bridge archive: %w", err)
	}
	got := hex.EncodeToString(sum.Sum(nil))
	if got != want {
		return fmt.Errorf("cursor-sdk-bridge archive SHA256 %s does not match the pinned %s; the download was changed or tampered with", got, want)
	}
	return nil
}

// bridgeReady is the JSON object on the bridge's stderr ready line.
type bridgeReady struct {
	SchemaVersion int    `json:"schemaVersion"`
	Transport     string `json:"transport"`
	Protocol      string `json:"protocol"`
	URL           string `json:"url"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	AuthTokenFile string `json:"authTokenFile"`
}

// parseBridgeReadyLine parses "cursor-sdk-bridge ready {json}" and fail-closes
// when schemaVersion, transport or protocol are wrong. Callers must not log
// the line verbatim (it can name an auth token file).
func parseBridgeReadyLine(line string) (bridgeReady, error) {
	var ready bridgeReady
	payload, ok := strings.CutPrefix(strings.TrimSpace(line), bridgeReadyPrefix)
	if !ok {
		return ready, fmt.Errorf("bridge ready line missing %q prefix", bridgeReadyPrefix)
	}
	if err := json.Unmarshal([]byte(payload), &ready); err != nil {
		return ready, fmt.Errorf("parse bridge ready line: %w", err)
	}
	if ready.SchemaVersion != bridgeReadySchema {
		return ready, fmt.Errorf("bridge ready schemaVersion %d, want %d", ready.SchemaVersion, bridgeReadySchema)
	}
	if ready.Transport != "tcp" {
		return ready, fmt.Errorf("bridge ready transport %q, want %q", ready.Transport, "tcp")
	}
	if ready.Protocol != "connect" {
		return ready, fmt.Errorf("bridge ready protocol %q, want %q", ready.Protocol, "connect")
	}
	if ready.URL == "" {
		return ready, fmt.Errorf("bridge ready line has no url")
	}
	if ready.AuthTokenFile == "" {
		return ready, fmt.Errorf("bridge ready line has no authTokenFile")
	}
	return ready, nil
}

// bridgeEnv builds the child environment for cursor-sdk-bridge from scratch.
// It takes PATH/LANG/TERM from baseEnviron when present, sets HOME, TMPDIR,
// CURSOR_API_KEY and CURSOR_SDK_CLIENT_LANGUAGE=go, and never inherits
// CURSOR_*, ANTHROPIC_* or CLAUDE* from the parent.
func bridgeEnv(baseEnviron []string, home, tmpdir, apiKey string) []string {
	inherited := map[string]string{}
	for _, entry := range baseEnviron {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "PATH", "LANG", "TERM":
			inherited[key] = value
		}
	}
	env := []string{}
	for _, key := range []string{"PATH", "LANG", "TERM"} {
		if value, ok := inherited[key]; ok {
			env = append(env, key+"="+value)
		}
	}
	env = append(env,
		"HOME="+home,
		"TMPDIR="+tmpdir,
		"CURSOR_API_KEY="+apiKey,
		"CURSOR_SDK_CLIENT_LANGUAGE=go",
	)
	return env
}

// bridgeCommandArgs are the production CLI args for a bridge child. Env must
// come from bridgeEnv. jsonlRoot enables ResumeAgent across bridge restarts.
// toolCallbackURL is the Connect base URL of Perch's CallCustomTool host
// (loopback only); the bridge appends the RPC path.
func bridgeCommandArgs(workspace, stateRoot, jsonlRoot, toolCallbackURL, toolCallbackAuth string) []string {
	args := []string{"--workspace", workspace, "--state-root", stateRoot}
	if jsonlRoot != "" {
		store, _ := json.Marshal(map[string]any{"type": "jsonl", "rootDir": jsonlRoot})
		args = append(args, "--local-store", string(store))
	}
	if toolCallbackURL != "" {
		args = append(args,
			"--tool-callback-url", toolCallbackURL,
			"--tool-callback-auth-token", toolCallbackAuth,
		)
	}
	return args
}

// bridgeRPC is the narrow probe surface Start uses before CreateAgent.
type bridgeRPC interface {
	getVersion(ctx context.Context) (bridgeVersionInfo, error)
	me(ctx context.Context, apiKey string) error
	listModels(ctx context.Context, apiKey string) ([]bridgeModel, error)
}

type bridgeVersionInfo struct {
	BridgeVersion   string   `json:"bridgeVersion"`
	ProtocolVersion string   `json:"protocolVersion"`
	Capabilities    []string `json:"capabilities"`
}

type bridgeModel struct {
	ID         string             `json:"id"`
	Parameters []bridgeModelParam `json:"parameters"`
}

type bridgeModelParam struct {
	ID     string          `json:"id"`
	Values bridgeParamVals `json:"values"`
}

// bridgeParamVals accepts both the spike summary form (["false","true"]) and
// the live ListModels form ([{"value":"false"},{"value":"true",...}]).
type bridgeParamVals []string

func (v *bridgeParamVals) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*v = nil
		return nil
	}
	var strings []string
	if err := json.Unmarshal(data, &strings); err == nil {
		*v = strings
		return nil
	}
	var objects []struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(data, &objects); err != nil {
		return fmt.Errorf("parameter values: %w", err)
	}
	out := make([]string, 0, len(objects))
	for _, o := range objects {
		out = append(out, o.Value)
	}
	*v = out
	return nil
}

// probeBridgeStartup fail-closes on a wrong protocol, missing capability,
// unauthorized Me, or a slot model (and fast param when required) absent
// from ListModels.
func probeBridgeStartup(ctx context.Context, client bridgeRPC, apiKey string, slots []CloudSlotConfig) error {
	ver, err := client.getVersion(ctx)
	if err != nil {
		return fmt.Errorf("cursor GetVersion: %w", err)
	}
	if ver.ProtocolVersion != bridgeProtocolVersion {
		return fmt.Errorf("cursor bridge protocol %q, want %q", ver.ProtocolVersion, bridgeProtocolVersion)
	}
	if !containsString(ver.Capabilities, bridgeCapabilityCreate) {
		return fmt.Errorf("cursor bridge missing capability %q", bridgeCapabilityCreate)
	}
	if err := client.me(ctx, apiKey); err != nil {
		return fmt.Errorf("cursor Me: %w", err)
	}
	models, err := client.listModels(ctx, apiKey)
	if err != nil {
		return fmt.Errorf("cursor ListModels: %w", err)
	}
	for _, slot := range slots {
		if slot.Model == "" {
			continue
		}
		if err := slotModelInCatalog(slot, models); err != nil {
			return err
		}
	}
	return nil
}

func slotModelInCatalog(slot CloudSlotConfig, models []bridgeModel) error {
	var found *bridgeModel
	for i := range models {
		if models[i].ID == slot.Model {
			found = &models[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("cursor ListModels does not include slot model %q", slot.Model)
	}
	if !slot.Fast {
		return nil
	}
	for _, p := range found.Parameters {
		if p.ID != "fast" {
			continue
		}
		if containsString(p.Values, "true") {
			return nil
		}
		return fmt.Errorf("cursor model %q has no fast=true param for a Fast slot", slot.Model)
	}
	return fmt.Errorf("cursor model %q has no fast param for a Fast slot", slot.Model)
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// cursorUsageCost is the list-price equivalent of usage for a Cursor model.
func cursorUsageCost(model string, fast bool, usage Usage) (float64, error) {
	key := model
	if fast {
		key = model + "-fast"
	}
	price, ok := cursorListPrices[key]
	if !ok {
		price, ok = cursorListPrices[model]
	}
	if !ok {
		return 0, fmt.Errorf("no Cursor list price for model %q", model)
	}
	if price.absoluteCache {
		return (float64(usage.Input)*price.input +
			float64(usage.CacheCreation)*price.cacheWrite +
			float64(usage.CacheRead)*price.cacheRead +
			float64(usage.Output)*price.output) / 1e6, nil
	}
	return (float64(usage.Input)*price.input +
		float64(usage.CacheCreation)*price.input*cacheWriteFactor +
		float64(usage.CacheRead)*price.input*cacheReadFactor +
		float64(usage.Output)*price.output) / 1e6, nil
}
