package perch

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBridge is an httptest server that speaks the Connect protocol the
// Cursor SDK bridge uses. It serves CreateAgent, Send, CancelRun and the
// startup probe RPCs.
type fakeBridge struct {
	t          *testing.T
	agentID    string
	model      string
	sendFrames []json.RawMessage
	// cancelCalled is set when CancelRun is invoked.
	cancelCalled bool
	cancelMu     sync.Mutex
	// failCreate makes CreateAgent return an error.
	failCreate string
	// failVersion makes GetVersion return a bad protocol.
	failVersion string
	// failMe makes Me return unauthorized.
	failMe string
	// models overrides ListModels items; nil uses a default composer-2.5 catalog.
	models []bridgeModel
	// requireBridgeAuth is the Connect Bearer token (ready-line authTokenFile).
	requireBridgeAuth string
	// requireAPIKey is CURSOR_API_KEY on options.apiKey for catalog/agent RPCs.
	requireAPIKey string
	// budgetGate, when set, pauses Send after the first usage frame until
	// CancelRun is observed (or the timeout elapses).
	budgetGate bool
	// setToolCallbackCalls counts SetToolCallback RPCs.
	setToolCallbackCalls int
	setToolCallbackMu    sync.Mutex
	// lastSetToolCallback is the JSON body of the latest SetToolCallback.
	lastSetToolCallback json.RawMessage
	// failSetToolCallback, when set, makes SetToolCallback return that error.
	failSetToolCallback string
}

// requireAuth sets the same value for bridge Bearer and options.apiKey.
func (b *fakeBridge) requireAuth(key string) {
	b.requireBridgeAuth = key
	b.requireAPIKey = key
}

// fakeCursor builds a cursorRunner with separate bridge Bearer and API key.
func fakeCursor(baseURL, bridgeAuth, apiKey string) *cursorRunner {
	return &cursorRunner{baseURL: baseURL, bridgeAuth: bridgeAuth, token: apiKey}
}

func newFakeBridge(t *testing.T) *fakeBridge {
	return &fakeBridge{
		t:       t,
		agentID: "agent-fake-001",
		model:   "composer-2.5",
	}
}

func (b *fakeBridge) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/sdk.v1.SdkBridgeControlService/GetVersion", b.handleGetVersion)
	mux.HandleFunc("/sdk.v1.SdkBridgeControlService/SetToolCallback", b.handleSetToolCallback)
	mux.HandleFunc("/sdk.v1.SdkCursorService/Me", b.handleMe)
	mux.HandleFunc("/sdk.v1.SdkCursorService/ListModels", b.handleListModels)
	mux.HandleFunc("/sdk.v1.SdkAgentService/CreateAgent", b.handleCreateAgent)
	mux.HandleFunc("/sdk.v1.SdkAgentService/ResumeAgent", b.handleResumeAgentHTTP)
	mux.HandleFunc("/sdk.v1.SdkAgentService/Send", b.handleSend)
	mux.HandleFunc("/sdk.v1.SdkAgentService/CancelRun", b.handleCancelRun)
	return mux
}

func (b *fakeBridge) handleSetToolCallback(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	raw, _ := io.ReadAll(r.Body)
	b.setToolCallbackMu.Lock()
	b.setToolCallbackCalls++
	b.lastSetToolCallback = append(json.RawMessage(nil), raw...)
	b.setToolCallbackMu.Unlock()
	if b.failSetToolCallback != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    "invalid_argument",
			"message": b.failSetToolCallback,
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{}`))
}

func (b *fakeBridge) handleResumeAgentHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	b.handleResumeAgent(w, r, raw)
}

func (b *fakeBridge) handleResumeAgent(w http.ResponseWriter, r *http.Request, body []byte) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	if !b.checkAPIKey(w, body) {
		return
	}
	var req struct {
		AgentID string `json:"agentId"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.AgentID == "" {
		http.Error(w, "bad ResumeAgent body", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"agentId": req.AgentID})
}

func (b *fakeBridge) handleGetVersion(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	if b.failVersion != "" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"bridgeVersion":   "1.0.0",
			"protocolVersion": "sdk.v0",
			"capabilities":    []string{"run.observe"},
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"bridgeVersion":   "1.0.0",
		"protocolVersion": "sdk.v1",
		"capabilities": []string{
			"agent.create", "agent.resume", "agent.send", "run.cancel", "cursor.catalog",
		},
	})
}

func (b *fakeBridge) handleMe(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	body, _ := io.ReadAll(r.Body)
	if !b.checkAPIKey(w, body) {
		return
	}
	if b.failMe != "" {
		http.Error(w, b.failMe, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"user": map[string]string{"userId": "fake"}})
}

func (b *fakeBridge) handleListModels(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	body, _ := io.ReadAll(r.Body)
	if !b.checkAPIKey(w, body) {
		return
	}
	items := b.models
	if items == nil {
		items = []bridgeModel{{
			ID:         b.model,
			Parameters: []bridgeModelParam{{ID: "fast", Values: []string{"false", "true"}}},
		}}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"items": items})
}

func (b *fakeBridge) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	if b.failCreate != "" {
		http.Error(w, b.failCreate, http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(r.Body)
	if !b.checkAPIKey(w, body) {
		return
	}
	var req struct {
		Options struct {
			APIKey string `json:"apiKey"`
			Model  struct {
				ID string `json:"id"`
			} `json:"model"`
		} `json:"options"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"agentId": b.agentID})
}

func (b *fakeBridge) handleSend(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	payload, ok := unwrapConnectJSON(raw)
	if !ok {
		http.Error(w, "Send body must be a Connect JSON frame", http.StatusBadRequest)
		return
	}
	if !b.checkAPIKey(w, payload) {
		return
	}
	w.Header().Set("Content-Type", "application/connect+json")
	flusher, _ := w.(http.Flusher)
	for _, frame := range b.sendFrames {
		writeConnectFrame(w, 0x00, frame)
		if flusher != nil {
			flusher.Flush()
		}
		if b.budgetGate && cursorFrameUsageOk(frame) {
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				b.cancelMu.Lock()
				done := b.cancelCalled
				b.cancelMu.Unlock()
				if done {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			cancelled := []json.RawMessage{
				json.RawMessage(`{"offset":"9","result":{"agentId":"a","runId":"run-budget","status":"RUN_LIFECYCLE_STATUS_CANCELLED","result":{"agentId":"a","runId":"run-budget","status":"RUN_LIFECYCLE_STATUS_CANCELLED","usage":{"inputTokens":"2000000","outputTokens":"1000","cacheReadTokens":"0","cacheWriteTokens":"0"}}}}`),
				json.RawMessage(`{"offset":"10","done":{"agentId":"a","runId":"run-budget"}}`),
			}
			for _, c := range cancelled {
				writeConnectFrame(w, 0x00, c)
			}
			writeConnectFrame(w, 0x02, []byte(`{}`))
			return
		}
	}
	writeConnectFrame(w, 0x02, []byte(`{}`))
}

func (b *fakeBridge) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	if !b.checkBridgeAuth(w, r) {
		return
	}
	b.cancelMu.Lock()
	b.cancelCalled = true
	b.cancelMu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{}`))
}

func (b *fakeBridge) checkBridgeAuth(w http.ResponseWriter, r *http.Request) bool {
	if b.requireBridgeAuth == "" {
		return true
	}
	if r.Header.Get("Authorization") != "Bearer "+b.requireBridgeAuth {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func (b *fakeBridge) checkAPIKey(w http.ResponseWriter, body []byte) bool {
	if b.requireAPIKey == "" {
		return true
	}
	var envelope struct {
		Options struct {
			APIKey string `json:"apiKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Options.APIKey != b.requireAPIKey {
		http.Error(w, "invalid api key", http.StatusUnauthorized)
		return false
	}
	return true
}

// unwrapConnectJSON returns the JSON payload of a single 0x00 Connect frame.
func unwrapConnectJSON(raw []byte) ([]byte, bool) {
	if len(raw) < 5 || raw[0] != 0x00 {
		return nil, false
	}
	n := binary.BigEndian.Uint32(raw[1:5])
	if int(n) != len(raw)-5 {
		return nil, false
	}
	return raw[5:], true
}

func writeConnectFrame(w io.Writer, flags byte, payload []byte) {
	binary.Write(w, binary.BigEndian, flags)
	binary.Write(w, binary.BigEndian, uint32(len(payload)))
	w.Write(payload)
}

func cursorFrameUsageOk(raw json.RawMessage) bool {
	_, ok := cursorFrameUsage(raw)
	return ok
}

// loadSendFrames loads a fixture JSON array into sendFrames.
func (b *fakeBridge) loadSendFrames(path string) {
	b.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(err)
	}
	var frames []json.RawMessage
	if err := json.Unmarshal(data, &frames); err != nil {
		b.t.Fatal(err)
	}
	b.sendFrames = frames
}

func TestCursorRunnerStartSucceeds(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	bridge.requireAuth("test-cursor-key")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "test-cursor-key", "test-cursor-key")
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate this ticket.",
	}

	turn, err := runner.Start(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Text != "SPIKE_OK" {
		t.Fatalf("want SPIKE_OK, got %q", turn.Text)
	}
	if !turn.Done {
		t.Fatal("want Done=true")
	}
	if turn.SessionID != "agent-fake-001" {
		t.Fatalf("want session=agent-fake-001, got %q", turn.SessionID)
	}
	if turn.Usage.Input != 3476 {
		t.Fatalf("want Input 3476, got %d", turn.Usage.Input)
	}
}

func TestCursorRunnerFinishedWithoutUsageErrors(t *testing.T) {
	finished := `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"agentId":"a","runId":"r","result":"ok","status":"RUN_LIFECYCLE_STATUS_FINISHED"}}}`
	bridge := newFakeBridge(t)
	bridge.sendFrames = []json.RawMessage{json.RawMessage(finished)}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate this.",
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "missing or invalid usage") {
		t.Fatalf("want missing usage error, got %v", err)
	}
	if errors.Is(err, ErrBudgetStop) {
		t.Fatal("missing usage must not be ErrBudgetStop")
	}
}

func TestCursorRunnerErrorStatusReturnsError(t *testing.T) {
	errorResult := `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_ERROR","result":{"agentId":"a","runId":"r","result":"something broke","status":"RUN_LIFECYCLE_STATUS_ERROR","usage":{"inputTokens":"100","outputTokens":"10","cacheReadTokens":"0","cacheWriteTokens":"0"}}}}`
	bridge := newFakeBridge(t)
	bridge.sendFrames = []json.RawMessage{json.RawMessage(errorResult)}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil {
		t.Fatal("want error for ERROR status")
	}
	if !strings.Contains(err.Error(), "cursor turn failed") {
		t.Fatalf("want 'cursor turn failed' error, got %v", err)
	}
	if errors.Is(err, ErrBudgetStop) {
		t.Fatal("ERROR status must not be ErrBudgetStop")
	}
}

func TestCursorRunnerRefusesUnknownStages(t *testing.T) {
	runner := &cursorRunner{baseURL: "http://127.0.0.1:1", bridgeAuth: "k", token: "k"}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:     "prototype",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Prototype.",
	})
	if err == nil || !strings.Contains(err.Error(), "prototype") {
		t.Fatalf("want unknown-stage refusal, got %v", err)
	}
}

func TestCursorRunnerRequiresConfigDirectoryToSpawn(t *testing.T) {
	runner := &cursorRunner{token: "k"}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	})
	if err == nil || !strings.Contains(err.Error(), "ConfigDirectory") {
		t.Fatalf("want ConfigDirectory error before spawn, got %v", err)
	}
}

func TestCursorRunnerRequiresAPIKeyOnEveryRPC(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireAuth("correct-key")
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "wrong-key", "wrong-key")
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want 401 error, got %v", err)
	}
}

func TestCursorRunnerExternalCancelIsNotBudgetStop(t *testing.T) {
	cancelledFrames := []json.RawMessage{
		json.RawMessage(`{"offset":"1","sdkMessage":{"type":"status","message":{"status":"RUNNING","type":"status"}}}`),
		json.RawMessage(`{"offset":"2","sdkMessage":{"type":"usage","message":{"type":"usage","usage":{"inputTokens":1000,"outputTokens":50,"cacheReadTokens":0,"cacheWriteTokens":0}}}}`),
		json.RawMessage(`{"offset":"3","result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_CANCELLED","result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_CANCELLED","usage":{"inputTokens":"1000","outputTokens":"50","cacheReadTokens":"0","cacheWriteTokens":"0"}}}}`),
		json.RawMessage(`{"offset":"4","done":{"agentId":"a","runId":"r"}}`),
	}
	bridge := newFakeBridge(t)
	bridge.sendFrames = cancelledFrames
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("want cancelled error, got %v", err)
	}
	if errors.Is(err, ErrBudgetStop) {
		t.Fatal("external cancel must not be ErrBudgetStop")
	}
}

func TestCursorRunnerBudgetBackstopUsesInjectedPrices(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.budgetGate = true
	bridge.sendFrames = []json.RawMessage{
		json.RawMessage(`{"offset":"1","sdkMessage":{"type":"status","message":{"run_id":"run-budget","status":"RUNNING","type":"status"}}}`),
		json.RawMessage(`{"offset":"2","sdkMessage":{"type":"usage","message":{"type":"usage","usage":{"inputTokens":1000,"outputTokens":0,"cacheReadTokens":0,"cacheWriteTokens":0}}}}`),
	}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{
		baseURL:          srv.URL,
		bridgeAuth:       "k",
		token:            "k",
		skipStartupProbe: true,
		priceUsage: func(string, bool, Usage) (float64, error) {
			return 1.0, nil // config-only model: $1 for this usage
		},
	}
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:        "rate",
		Directory:    t.TempDir(),
		Cloud:        CloudSlotConfig{Auth: "cursor-api-key", Model: "custom-only-in-config"},
		Prompt:       "Rate.",
		MaxBudgetUSD: 0.5,
	})
	if err == nil || !errors.Is(err, ErrBudgetStop) {
		t.Fatalf("want ErrBudgetStop from injected prices, got %v", err)
	}
}

func TestCursorRunnerBudgetBackstopFailsClosedWithoutPrice(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.sendFrames = []json.RawMessage{
		json.RawMessage(`{"offset":"1","sdkMessage":{"type":"status","message":{"run_id":"run-budget","status":"RUNNING","type":"status"}}}`),
		json.RawMessage(`{"offset":"2","sdkMessage":{"type":"usage","message":{"type":"usage","usage":{"inputTokens":1000,"outputTokens":0,"cacheReadTokens":0,"cacheWriteTokens":0}}}}`),
		json.RawMessage(`{"offset":"3","result":{"agentId":"a","runId":"run-budget","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"agentId":"a","runId":"run-budget","result":"ok","status":"RUN_LIFECYCLE_STATUS_FINISHED","usage":{"inputTokens":"1000","outputTokens":"0","cacheReadTokens":"0","cacheWriteTokens":"0"}}}}`),
	}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	runner.skipStartupProbe = true
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:        "rate",
		Directory:    t.TempDir(),
		Cloud:        CloudSlotConfig{Auth: "cursor-api-key", Model: "custom-only-in-config"},
		Prompt:       "Rate.",
		MaxBudgetUSD: 0.5,
	})
	if err == nil || !strings.Contains(err.Error(), "cannot enforce spending cap") {
		t.Fatalf("want fail-closed pricing error, got %v", err)
	}
}

func TestCursorRunnerKeepaliveIgnored(t *testing.T) {
	keepalive := json.RawMessage(`{"keepalive":true}`)
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	bridge.sendFrames = append([]json.RawMessage{keepalive}, bridge.sendFrames...)
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	}

	turn, err := runner.Start(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Text != "SPIKE_OK" {
		t.Fatalf("want SPIKE_OK, got %q", turn.Text)
	}
}

func TestCursorRunnerStartRunsStartupProbe(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireAuth("start-probe-key")
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	bridge.failVersion = "wrong"
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "start-probe-key", "start-probe-key")
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	})
	if err == nil || !strings.Contains(err.Error(), "protocol") {
		t.Fatalf("want startup protocol failure, got %v", err)
	}
}

func TestCursorRunnerCancelRunOnBudget(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.budgetGate = true
	bridge.sendFrames = []json.RawMessage{
		json.RawMessage(`{"offset":"1","sdkMessage":{"type":"status","message":{"run_id":"run-budget","status":"RUNNING","type":"status"}}}`),
		json.RawMessage(`{"offset":"2","sdkMessage":{"type":"usage","message":{"type":"usage","usage":{"inputTokens":2000000,"outputTokens":1000,"cacheReadTokens":0,"cacheWriteTokens":0}}}}`),
	}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "k", "k")
	request := StageRequest{
		Stage:        "rate",
		Directory:    t.TempDir(),
		Cloud:        CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:       "Rate.",
		MaxBudgetUSD: 0.01, // 2M input tokens at $0.50/M is $1.00
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil || !errors.Is(err, ErrBudgetStop) {
		t.Fatalf("want ErrBudgetStop, got %v", err)
	}
	bridge.cancelMu.Lock()
	called := bridge.cancelCalled
	bridge.cancelMu.Unlock()
	if !called {
		t.Fatal("want CancelRun called when usage crossed MaxBudgetUSD")
	}
}

func TestFakeBridgeRejectsUnframedSend(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireAuth("bridge-tok")
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	body := []byte(`{"agentId":"a","message":{"text":"hi"},"options":{"apiKey":"bridge-tok"}}`)
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/sdk.v1.SdkAgentService/Send", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer bridge-tok")
	req.Header.Set("Content-Type", "application/connect+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("want 400 for unframed Send, got %d", resp.StatusCode)
	}
}

func TestCursorRunnerSeparateBridgeAuthAndAPIKey(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "bridge-tok"
	bridge.requireAPIKey = "cursor-api-key"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "bridge-tok", "cursor-api-key")
	turn, err := runner.Start(context.Background(), StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Text != "SPIKE_OK" {
		t.Fatalf("want SPIKE_OK, got %q", turn.Text)
	}
}

func TestCursorRunnerAPIKeyIsNotAcceptedAsBridgeAuth(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "bridge-tok"
	bridge.requireAPIKey = "cursor-api-key"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	// Regression: using the API key as the Connect Bearer must fail.
	runner := fakeCursor(srv.URL, "cursor-api-key", "cursor-api-key")
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want 401 when API key is used as bridge Bearer, got %v", err)
	}
}

func TestCursorRunnerWrongAPIKeyRejected(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireBridgeAuth = "bridge-tok"
	bridge.requireAPIKey = "cursor-api-key"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := fakeCursor(srv.URL, "bridge-tok", "wrong-api-key")
	_, err := runner.Start(context.Background(), StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("want 401 for wrong API key, got %v", err)
	}
}
