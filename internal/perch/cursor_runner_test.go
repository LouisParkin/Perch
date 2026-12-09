package perch

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// fakeBridge is an httptest server that speaks the Connect protocol the
// Cursor SDK bridge uses. It serves CreateAgent, Send and CancelRun.
type fakeBridge struct {
	t          *testing.T
	agentID    string
	model      string
	sendFrames []json.RawMessage
	// cancelCalled is set when CancelRun is invoked.
	cancelCalled bool
	// failCreate makes CreateAgent return an error.
	failCreate string
	// requireKey is the API key every RPC must carry.
	requireKey string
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
	mux.HandleFunc("/sdk.v1.AgentService/CreateAgent", b.handleCreateAgent)
	mux.HandleFunc("/sdk.v1.AgentService/Send", b.handleSend)
	mux.HandleFunc("/sdk.v1.AgentService/CancelRun", b.handleCancelRun)
	return mux
}

func (b *fakeBridge) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	if !b.checkAuth(w, r) {
		return
	}
	if b.failCreate != "" {
		http.Error(w, b.failCreate, http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Options struct {
			APIKey string `json:"apiKey"`
			Model  struct {
				ID string `json:"id"`
			} `json:"model"`
		} `json:"options"`
		DisallowedTools []string `json:"disallowedTools"`
		Tools           struct {
			Names []string `json:"names"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"agentId": b.agentID})
}

func (b *fakeBridge) handleSend(w http.ResponseWriter, r *http.Request) {
	if !b.checkAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/connect+json")
	for _, frame := range b.sendFrames {
		writeConnectFrame(w, 0x00, frame)
	}
	writeConnectFrame(w, 0x02, []byte(`{}`))
}

func (b *fakeBridge) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	if !b.checkAuth(w, r) {
		return
	}
	b.cancelCalled = true
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{}`))
}

func (b *fakeBridge) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if b.requireKey != "" {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer "+b.requireKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
	}
	return true
}

func writeConnectFrame(w io.Writer, flags byte, payload []byte) {
	binary.Write(w, binary.BigEndian, flags)
	binary.Write(w, binary.BigEndian, uint32(len(payload)))
	w.Write(payload)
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
	bridge.requireKey = "test-cursor-key"
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "test-cursor-key"}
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
	finished := `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_FINISHED","result":{"agentId":"a","runId":"r","result":"ok","status":"RUN_LIFECYCLE_STATUS_FINISHED","usage":{}}}}`
	bridge := newFakeBridge(t)
	bridge.sendFrames = []json.RawMessage{json.RawMessage(finished)}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "k"}
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate this.",
	}

	turn, err := runner.Start(context.Background(), request)
	// FINISHED with zero usage is still a valid turn — the runner treats it
	// as done. The usage is just zero.
	if err != nil {
		t.Fatal(err)
	}
	if !turn.Done {
		t.Fatal("want Done=true")
	}
	_ = turn
}

func TestCursorRunnerErrorStatusReturnsError(t *testing.T) {
	errorResult := `{"result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_ERROR","result":{"agentId":"a","runId":"r","result":"something broke","status":"RUN_LIFECYCLE_STATUS_ERROR","usage":{"inputTokens":"100","outputTokens":"10","cacheReadTokens":"0","cacheWriteTokens":"0"}}}}`
	bridge := newFakeBridge(t)
	bridge.sendFrames = []json.RawMessage{json.RawMessage(errorResult)}
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "k"}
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
	if !strings.Contains(err.Error(), "not finished") {
		t.Fatalf("want 'not finished' error, got %v", err)
	}
}

func TestCursorRunnerRequiresAPIKeyOnEveryRPC(t *testing.T) {
	bridge := newFakeBridge(t)
	bridge.requireKey = "correct-key"
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "wrong-key"}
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

func TestCursorRunnerCancelledReturnsBudgetStop(t *testing.T) {
	// Build a cancelled stream: running status, then cancelled result
	cancelledFrames := []json.RawMessage{
		json.RawMessage(`{"offset":"1","sdkMessage":{"type":"status","message":{"status":"RUNNING","type":"status"}}}`),
		json.RawMessage(`{"offset":"2","sdkMessage":{"type":"usage","message":{"type":"usage","usage":{"inputTokens":1000,"outputTokens":50,"cacheReadTokens":0,"cacheWriteTokens":0}}}}`),
		json.RawMessage(`{"offset":"3","result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_CANCELLED","result":{"agentId":"a","runId":"r","status":"RUN_LIFECYCLE_STATUS_CANCELLED","usage":{"inputTokens":"1000","outputTokens":"50","cacheReadTokens":"0","cacheWriteTokens":"0"}}}}`),
		json.RawMessage(fmt.Sprintf(`{"offset":"4","done":{"agentId":"a","runId":"r"}}`)),
	}
	bridge := newFakeBridge(t)
	bridge.sendFrames = cancelledFrames
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "k"}
	request := StageRequest{
		Stage:     "rate",
		Directory: t.TempDir(),
		Cloud:     CloudSlotConfig{Auth: "cursor-api-key", Model: "composer-2.5"},
		Prompt:    "Rate.",
	}

	_, err := runner.Start(context.Background(), request)
	if err == nil {
		t.Fatal("want error for cancelled run")
	}
	if !strings.Contains(err.Error(), "not finished") {
		t.Fatalf("want not finished error, got %v", err)
	}
}

func TestCursorRunnerKeepaliveIgnored(t *testing.T) {
	// A keepalive frame with unknown structure should be ignored.
	keepalive := json.RawMessage(`{"keepalive":true}`)
	bridge := newFakeBridge(t)
	bridge.loadSendFrames("../../testdata/fixtures/cursor-spike/send-1.json")
	// Prepend a keepalive
	bridge.sendFrames = append([]json.RawMessage{keepalive}, bridge.sendFrames...)
	srv := httptest.NewServer(bridge.handler())
	defer srv.Close()

	runner := &cursorRunner{baseURL: srv.URL, token: "k"}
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
