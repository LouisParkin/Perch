package perch

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestDispatchRunnerRoutesCursorAPIKeyToCursorBackend(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	bridge.requireKey = "test-cursor-dispatch-key"
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	t.Setenv("CURSOR_API_KEY", "test-cursor-dispatch-key")

	runner := Runner()
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud: CloudSlotConfig{
			Auth:      "cursor-api-key",
			Model:     "composer-2.5",
			APIKeyEnv: "CURSOR_API_KEY",
			Region:    srv.URL, // Region carries the bridge URL in tests.
		},
		Prompt: "Rate this ticket.",
	}

	turn, err := runner.Start(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Text != "SPIKE_OK" {
		t.Fatalf("want SPIKE_OK from cursor backend, got %q", turn.Text)
	}
	if !turn.Done {
		t.Fatal("want Done=true")
	}
}

func TestDispatchRunnerRoutesAPIKeyToClaude(t *testing.T) {
	// A minimal test: pick returns the Claude runner for api-key auth.
	runner := &dispatchRunner{claude: &ClaudeRunner{Executable: "/nonexistent"}}
	request := StageRequest{
		Stage: "rate",
		Cloud: CloudSlotConfig{Auth: "api-key", Model: "claude-sonnet-5-5", APIKeyEnv: "TEST_KEY"},
	}

	t.Setenv("TEST_KEY", "sk-ant-test-value")

	picked, err := runner.pick(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := picked.(*ClaudeRunner); !ok {
		t.Fatalf("want *ClaudeRunner for api-key auth, got %T", picked)
	}
}

func TestDispatchRunnerRoutesLocalToClaude(t *testing.T) {
	runner := &dispatchRunner{claude: &ClaudeRunner{Executable: "/nonexistent"}}
	request := StageRequest{
		Stage: "rate",
		Slot:  routeLocal,
	}

	picked, err := runner.pick(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := picked.(*ClaudeRunner); !ok {
		t.Fatalf("want *ClaudeRunner for local, got %T", picked)
	}
}

func TestDispatchRunnerRejectsMissingCursorKey(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "")
	runner := Runner()
	request := StageRequest{
		Stage: "rate",
		Cloud: CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5", APIKeyEnv: "CURSOR_API_KEY"},
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil || err.Error() != "credential environment variable CURSOR_API_KEY is empty" {
		t.Fatalf("want empty key error, got %v", err)
	}
}

func TestCursorPricingComposer25(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"

[slots.workhorse]
model = "composer-2.5"

[slots.fast]
model = "composer-2.5"
fast = true
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}

	// workhorse = composer-2.5 (not fast)
	price, ok := config.price("workhorse")
	if !ok {
		t.Fatal("want workhorse priced")
	}
	if price.input != 0.5 || price.output != 2.5 {
		t.Fatalf("want composer-2.5 prices, got input=%v output=%v", price.input, price.output)
	}
	if price.cacheRead != 0.2 {
		t.Fatalf("want cacheRead 0.2, got %v", price.cacheRead)
	}
	if !price.absoluteCache {
		t.Fatal("want absoluteCache=true for cursor prices")
	}

	// fast = composer-2.5 fast=true
	fastPrice, ok := config.price("fast")
	if !ok {
		t.Fatal("want fast priced")
	}
	if fastPrice.input != 3.0 || fastPrice.output != 15.0 {
		t.Fatalf("want composer-2.5-fast prices, got input=%v output=%v", fastPrice.input, fastPrice.output)
	}
}

func TestLedgerPricesCursorAbsoluteCache(t *testing.T) {
	t.Setenv("CURSOR_API_KEY", "k")
	file := writeTestConfig(t, `[cloud]
auth = "cursor-api-key"
api_key_env = "CURSOR_API_KEY"

[slots.frontier]
model = "claude-opus-5-5"

[slots.workhorse]
model = "composer-2.5"
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}

	f := &ledgerFixture{t: t, runDir: t.TempDir(), config: config, cap: 1000,
		clock: &ledgerClock{}, terminal: &scriptedTerminal{}}
	state := &runState{}
	f.open(state)

	// composer-2.5: input=0.5, output=2.5, cacheRead=0.2 (absolute)
	// 1M input + 500K cacheRead + 100K output
	// cost = (1_000_000 * 0.5 + 500_000 * 0.2 + 100_000 * 2.5) / 1e6
	//      = (500_000 + 100_000 + 250_000) / 1e6 = 0.85
	usage := Usage{Input: 1_000_000, Output: 100_000, CacheRead: 500_000}
	_, err = f.ledger.Charge(context.Background(),
		Charge{Stage: "rate", Route: Route{Slot: "workhorse", Label: "workhorse"}, Short: true, Transcript: "rate-001"},
		func(float64) (Turn, error) {
			return Turn{Text: "easy: small", Usage: usage, Transcript: []byte(`{}`)}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	// Allow small float rounding.
	if state.Cost < 0.849 || state.Cost > 0.851 {
		t.Fatalf("want cost ~$0.85, got $%.6f", state.Cost)
	}
}

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	file := dir + "/config.toml"
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestCursorDisallowedToolsListIsComplete(t *testing.T) {
	tools := cursorDisallowedTools()
	required := []string{"shell", "task", "webSearch", "webFetch", "askQuestion"}
	for _, want := range required {
		found := false
		for _, got := range tools {
			if got == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing disallowed tool %q", want)
		}
	}
}

func TestCreateAgentSendsCorrectFields(t *testing.T) {
	var received json.RawMessage
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(&captureHandler{bridge: bridge, captured: &received})
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "k"}
	request := StageRequest{
		Stage:     "rate",
		Directory: "/tmp/test-project",
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate this.",
	}

	_, _ = runner.Start(context.Background(), request)

	var body struct {
		Local struct {
			WorkspaceRootPath string   `json:"workspaceRootPath"`
			SettingSources    []string `json:"settingSources"`
		} `json:"local"`
		Tools struct {
			Names []string `json:"names"`
		} `json:"tools"`
		DisallowedTools []string `json:"disallowedTools"`
		Options         struct {
			APIKey string `json:"apiKey"`
		} `json:"options"`
	}
	if received != nil {
		if err := json.Unmarshal(received, &body); err != nil {
			t.Fatal(err)
		}
	}
	if body.Local.WorkspaceRootPath != "/tmp/test-project" {
		t.Fatalf("want workspace /tmp/test-project, got %q", body.Local.WorkspaceRootPath)
	}
	if len(body.Tools.Names) != 0 {
		t.Fatalf("rate Stage must have empty tools, got %v", body.Tools.Names)
	}
	if body.Options.APIKey != "k" {
		t.Fatalf("want apiKey on options, got %q", body.Options.APIKey)
	}
}

// captureHandler wraps the fake bridge and captures the request body of the
// first CreateAgent call.
type captureHandler struct {
	bridge   *fakeBridge
	captured *json.RawMessage
}

func (h *captureHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/sdk.v1.AgentService/CreateAgent" && *h.captured == nil {
		body, _ := io.ReadAll(r.Body)
		raw := json.RawMessage(body)
		*h.captured = raw
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	h.bridge.handler().ServeHTTP(w, r)
}
