package perch

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	tierCloudOnly = "cloud-only"
	tierLight     = "light"
	tierFull      = "full"
)

// localModels maps the served model ids of the allowlisted Local models
// (Spec story 12) to their names. A served id must match exactly: `coli
// serve` announces colibri's registry id unless started with --model-id, and
// the catalog id is what the coli launcher and Perch's own setup pass there.
var localModels = map[string]string{
	"qwen36-35b":                  "Qwen3.6-35B-A3B",
	"qwen3.6-colibri":             "Qwen3.6-35B-A3B",
	"qwen3-coder-30b":             "Qwen3-Coder-30B-A3B",
	"qwen3-coder-30b-a3b-colibri": "Qwen3-Coder-30B-A3B",
}

const (
	identityTimeout  = 10 * time.Second
	benchmarkTimeout = 10 * time.Minute
	// benchmarkChars is about 8k tokens of English and code.
	benchmarkChars        = 33000
	benchmarkDecodeTokens = 128
)

// localClient never follows redirects: a redirect would forward Project
// content to an address the developer did not configure.
var localClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// localMeasurement is what Tier measurement found. It is kept in machine
// state (never the config file) and snapshotted into each Run's state.json.
type localMeasurement struct {
	URL     string  `json:"url"`
	Model   string  `json:"model"`
	Context int     `json:"context_length"`
	Prefill float64 `json:"prefill_tokens_per_second"`
	Decode  float64 `json:"decode_tokens_per_second"`
	Tier    string  `json:"tier"`
}

func (t tierThresholds) tier(m localMeasurement) string {
	switch {
	case m.Decode < t.LightDecode:
		return tierCloudOnly
	case m.Prefill >= t.FullPrefill && m.Decode >= t.FullDecode && m.Context >= t.FullContext:
		return tierFull
	default:
		return tierLight
	}
}

func (m localMeasurement) String() string {
	context := "an unreported context"
	if m.Context > 0 {
		context = fmt.Sprintf("a %d-token context", m.Context)
	}
	return fmt.Sprintf("%s serves %s with %s; prefill %.0f tok/s, decode %.1f tok/s: Tier %s.",
		m.URL, m.Model, context, m.Prefill, m.Decode, m.Tier)
}

func localStatePath() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "perch", "local-endpoint.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "perch", "local-endpoint.json"), nil
}

func loadMeasurement() (localMeasurement, bool) {
	var m localMeasurement
	path, err := localStatePath()
	if err != nil {
		return m, false
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &m) != nil {
		return m, false
	}
	return m, true
}

func saveMeasurement(m localMeasurement) error {
	path, err := localStatePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

// localAcquisition is the endpoint's measured Tier, or why it is unavailable
// (the cloud-only Tier, with nothing sent to it beyond the identity check).
type localAcquisition struct {
	localMeasurement
	// Fresh says the Tier was measured now rather than loaded.
	Fresh       bool
	Unavailable error
}

func (a localAcquisition) unavailableStatus() string {
	return fmt.Sprintf("%s is unavailable (%v)", a.URL, a.Unavailable)
}

// acquireLocal runs the identity check and returns the endpoint's measured
// Tier, measuring and saving it when the endpoint is new, has changed, or
// remeasure is set. An unavailable endpoint is not an error; err is a
// failure to save the measurement.
func acquireLocal(ctx context.Context, config *localConfig, clock Clock, remeasure bool) (localAcquisition, error) {
	a := measureLocal(ctx, config, clock, remeasure)
	if a.Unavailable == nil && a.Fresh {
		if err := saveMeasurement(a.localMeasurement); err != nil {
			return a, fmt.Errorf("save the measured Tier: %w", err)
		}
	}
	return a, nil
}

func measureLocal(ctx context.Context, config *localConfig, clock Clock, remeasure bool) localAcquisition {
	unavailable := func(err error) localAcquisition {
		return localAcquisition{localMeasurement: localMeasurement{URL: config.URL, Tier: tierCloudOnly}, Unavailable: err}
	}
	model, contextLength, err := identify(ctx, config)
	if err != nil {
		return unavailable(err)
	}
	m := localMeasurement{URL: config.URL, Model: model, Context: contextLength}
	if saved, ok := loadMeasurement(); ok && !remeasure && saved.URL == m.URL && saved.Model == m.Model && saved.Context == m.Context {
		saved.Tier = config.Thresholds.tier(saved)
		return localAcquisition{localMeasurement: saved}
	}
	m.Prefill, m.Decode, err = benchmark(ctx, config, model, clock)
	if err != nil {
		return unavailable(err)
	}
	m.Tier = config.Thresholds.tier(m)
	return localAcquisition{localMeasurement: m, Fresh: true}
}

func localRequest(ctx context.Context, config *localConfig, method, path string, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, config.URL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("anthropic-version", "2023-06-01")
	if body != nil {
		request.Header.Set("content-type", "application/json")
	}
	if config.APIKeyEnv != "" {
		request.Header.Set("x-api-key", os.Getenv(config.APIKeyEnv))
	}
	return localClient.Do(request)
}

func identify(ctx context.Context, config *localConfig) (string, int, error) {
	if config.APIKeyEnv != "" && os.Getenv(config.APIKeyEnv) == "" {
		return "", 0, fmt.Errorf("local.api_key_env %s is empty", config.APIKeyEnv)
	}
	ctx, cancel := context.WithTimeout(ctx, identityTimeout)
	defer cancel()
	health, err := localRequest(ctx, config, http.MethodGet, "/health", nil)
	if err != nil {
		return "", 0, fmt.Errorf("/health: %w", err)
	}
	health.Body.Close()
	if health.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("/health answered %s", health.Status)
	}
	response, err := localRequest(ctx, config, http.MethodGet, "/v1/models", nil)
	if err != nil {
		return "", 0, fmt.Errorf("/v1/models: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("/v1/models answered %s", response.Status)
	}
	var models struct {
		Data []struct {
			ID      string `json:"id"`
			Context int    `json:"context_length"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&models); err != nil {
		return "", 0, fmt.Errorf("/v1/models: %w", err)
	}
	var served []string
	for _, model := range models.Data {
		if _, ok := localModels[model.ID]; ok {
			return model.ID, model.Context, nil
		}
		served = append(served, model.ID)
	}
	return "", 0, fmt.Errorf("/v1/models lists no allowlisted model (served: %s)", strings.Join(served, ", "))
}

// localReply is one /v1/messages exchange.
type localReply struct {
	Text       string
	Usage      Usage
	Transcript []byte
}

// errLocalUnavailable marks a call the endpoint did not answer or failed
// with a 5xx, as opposed to one it answered badly or rejected.
var errLocalUnavailable = errors.New("Local endpoint unavailable")

func message(ctx context.Context, config *localConfig, model, prompt string, maxTokens int) (localReply, error) {
	request, err := json.Marshal(map[string]any{
		"model": model, "max_tokens": maxTokens,
		"messages": []any{map[string]any{"role": "user", "content": prompt}},
		// Qwen3.6 thinks by default on colibri unless thinking is disabled.
		"thinking": map[string]any{"type": "disabled"},
	})
	if err != nil {
		return localReply{}, err
	}
	reply := localReply{}
	response, err := localRequest(ctx, config, http.MethodPost, "/v1/messages", request)
	if err != nil {
		if ctx.Err() != nil {
			return reply, ctx.Err()
		}
		return reply, fmt.Errorf("%w: %v", errLocalUnavailable, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	reply.Transcript = transcriptLine(request, body)
	if err != nil {
		if ctx.Err() != nil {
			return reply, ctx.Err()
		}
		return reply, fmt.Errorf("%w: %v", errLocalUnavailable, err)
	}
	switch {
	case response.StatusCode >= 500:
		return reply, fmt.Errorf("%w: /v1/messages answered %s", errLocalUnavailable, response.Status)
	case response.StatusCode != http.StatusOK:
		// A 4xx (such as a prompt over the context) rejects this call, not
		// the endpoint.
		return reply, fmt.Errorf("/v1/messages answered %s", response.Status)
	}
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			Input  int64 `json:"input_tokens"`
			Output int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return reply, fmt.Errorf("malformed /v1/messages reply: %w", err)
	}
	var text []string
	for _, block := range parsed.Content {
		if block.Type == "text" {
			text = append(text, block.Text)
		}
	}
	reply.Text = strings.Join(text, "")
	reply.Usage = Usage{Input: parsed.Usage.Input, Output: parsed.Usage.Output}
	return reply, nil
}

func transcriptLine(request, response []byte) []byte {
	line, err := json.Marshal(map[string]json.RawMessage{"request": request, "response": jsonOrString(response)})
	if err != nil {
		return nil
	}
	return line
}

func jsonOrString(data []byte) json.RawMessage {
	if json.Valid(data) {
		return data
	}
	quoted, _ := json.Marshal(string(data))
	return quoted
}

// benchmark measures prefill and decode speed with two calls on the Clock:
// an ~8k-token prompt that decodes one token, and a short prompt that decodes
// many. Each starts with a fresh nonce, because colibri reuses a cached
// prompt prefix and would otherwise skip the prefill being measured.
func benchmark(ctx context.Context, config *localConfig, model string, clock Clock) (float64, float64, error) {
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return 0, 0, err
	}
	tag := "Perch benchmark " + hex.EncodeToString(nonce)
	var filler strings.Builder
	filler.WriteString(tag + ". Read the following text, then reply with the single word OK.\n\n")
	for i := 0; filler.Len() < benchmarkChars; i++ {
		fmt.Fprintf(&filler, "Line %d: func handle%d(w http.ResponseWriter, r *http.Request) { limiter.Allow(r.RemoteAddr) }\n", i, i)
	}
	long, longElapsed, err := timedMessage(ctx, config, model, filler.String(), 1, clock)
	if err != nil {
		return 0, 0, err
	}
	short, shortElapsed, err := timedMessage(ctx, config, model,
		tag+": count upwards from 1, separated by spaces, and do not stop.", benchmarkDecodeTokens, clock)
	if err != nil {
		return 0, 0, err
	}
	// Solve elapsed = input/prefill + output/decode for both calls.
	inA, outA, inB, outB := float64(long.Usage.Input), float64(long.Usage.Output), float64(short.Usage.Input), float64(short.Usage.Output)
	if inA <= 0 || outB <= 0 {
		return 0, 0, fmt.Errorf("benchmark: /v1/messages reported no token usage")
	}
	det := inA*outB - outA*inB
	perPrefill := (longElapsed*outB - outA*shortElapsed) / det
	perDecode := (inA*shortElapsed - inB*longElapsed) / det
	if det <= 0 || perPrefill <= 0 || perDecode <= 0 {
		perPrefill, perDecode = longElapsed/inA, shortElapsed/outB
	}
	if perPrefill <= 0 || perDecode <= 0 {
		return 0, 0, fmt.Errorf("benchmark: the Clock did not advance")
	}
	return 1 / perPrefill, 1 / perDecode, nil
}

func timedMessage(ctx context.Context, config *localConfig, model, prompt string, maxTokens int, clock Clock) (localReply, float64, error) {
	ctx, cancel := context.WithTimeout(ctx, benchmarkTimeout)
	defer cancel()
	start := clock.Now()
	reply, err := message(ctx, config, model, prompt, maxTokens)
	if err != nil {
		return reply, 0, fmt.Errorf("benchmark: %w", err)
	}
	return reply, clock.Now().Sub(start).Seconds(), nil
}
