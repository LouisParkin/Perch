package perch

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// cursorRunner is the unexported Cursor SDK bridge backend for Cloud slots
// with auth = "cursor-api-key". It speaks the Connect unary+streaming
// protocol to the bridge process (or, in tests, to an httptest server).
type cursorRunner struct {
	// baseURL is the bridge's HTTP base URL, e.g. "http://127.0.0.1:43581".
	baseURL string
	// token is the CURSOR_API_KEY value.
	token string
}

// cursorStart runs a single-turn rate Stage: CreateAgent, Send with preamble,
// parse the stream, and return the Turn.
func (r *cursorRunner) Start(ctx context.Context, request StageRequest) (Turn, error) {
	stage, ok := stageRunners[request.Stage]
	if !ok {
		return Turn{}, fmt.Errorf("unsupported Stage %q", request.Stage)
	}

	agentID, err := r.createAgent(ctx, request)
	if err != nil {
		return Turn{}, fmt.Errorf("cursor CreateAgent: %w", err)
	}

	prompt := request.Prompt
	if stage.steering != "" {
		prompt = "<perch-steering>\n" + stage.steering + "\n</perch-steering>\n\n" + prompt
	}

	turn, err := r.send(ctx, agentID, prompt, request)
	if err != nil {
		return turn, err
	}

	turn.SessionID = agentID
	return turn, nil
}

func (r *cursorRunner) Continue(ctx context.Context, request StageRequest, session, answer string) (Turn, error) {
	if session == "" {
		return Turn{}, fmt.Errorf("cannot continue without a session ID")
	}
	turn, err := r.send(ctx, session, answer, request)
	if err != nil {
		return turn, err
	}
	turn.SessionID = session
	return turn, nil
}

func (r *cursorRunner) createAgent(ctx context.Context, request StageRequest) (string, error) {
	type modelParam struct {
		ID    string `json:"id"`
		Value string `json:"value"`
	}
	type modelSpec struct {
		ID     string       `json:"id"`
		Params []modelParam `json:"params,omitempty"`
	}

	body := map[string]any{
		"local": map[string]any{
			"workspaceRootPath": request.Directory,
			"settingSources":    []string{"SETTING_SOURCE_USER"},
		},
		"tools": map[string]any{
			"names": []string{},
		},
		"disallowedTools": cursorDisallowedTools(),
		"options": map[string]any{
			"apiKey": r.token,
			"model":  r.modelSpec(request),
		},
	}

	data, err := json.Marshal(body)
	if err != nil {
		return "", err
	}

	resp, err := r.connectUnary(ctx, "/sdk.v1.AgentService/CreateAgent", data)
	if err != nil {
		return "", err
	}

	var result struct {
		AgentID string `json:"agentId"`
	}
	if err := json.Unmarshal(resp, &result); err != nil {
		return "", fmt.Errorf("parse CreateAgent response: %w", err)
	}
	if result.AgentID == "" {
		return "", fmt.Errorf("CreateAgent returned no agent ID")
	}
	return result.AgentID, nil
}

func (r *cursorRunner) send(ctx context.Context, agentID, message string, request StageRequest) (Turn, error) {
	body := map[string]any{
		"agentId": agentID,
		"message": message,
		"options": map[string]any{
			"apiKey": r.token,
			"model":  r.modelSpec(request),
		},
	}

	data, err := json.Marshal(body)
	if err != nil {
		return Turn{}, err
	}

	frames, transcript, err := r.connectStream(ctx, "/sdk.v1.AgentService/Send", data)
	if err != nil {
		return Turn{}, fmt.Errorf("cursor Send: %w", err)
	}

	turn, err := parseCursorStream(frames)
	turn.Transcript = transcript
	if err != nil {
		return turn, fmt.Errorf("cursor Send stream: %w", err)
	}

	if !turn.Done {
		if turn.Usage == (Usage{}) {
			return turn, fmt.Errorf("cursor turn FINISHED without usage")
		}
		return turn, fmt.Errorf("cursor turn not finished: %w", ErrBudgetStop)
	}

	if turn.Usage.Input < 0 || turn.Usage.Output < 0 || turn.Usage.CacheRead < 0 || turn.Usage.CacheCreation < 0 {
		return turn, fmt.Errorf("cursor result has negative usage")
	}

	return turn, nil
}

func (r *cursorRunner) modelSpec(request StageRequest) map[string]any {
	spec := map[string]any{"id": request.Cloud.Model}
	// The fast param is signalled by the slot settings.
	return spec
}

func cursorDisallowedTools() []string {
	return []string{
		"shell", "task", "webSearch", "webFetch", "askQuestion",
		"execute", "delete", "mcpAuth", "computerUse",
		"generateImage", "generateVideo",
	}
}

// connectUnary makes a Connect unary POST and returns the response body.
func (r *cursorRunner) connectUnary(ctx context.Context, path string, body []byte) ([]byte, error) {
	url := strings.TrimSuffix(r.baseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("connect %s: %s: %s", path, resp.Status, string(data))
	}
	return data, nil
}

// connectStream makes a Connect streaming POST and returns the parsed frames.
// The bridge frames as: 0x00 + big-endian u32 len + JSON for each message,
// 0x02 flag for end-of-stream.
func (r *cursorRunner) connectStream(ctx context.Context, path string, body []byte) ([]json.RawMessage, []byte, error) {
	url := strings.TrimSuffix(r.baseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, nil, fmt.Errorf("connect stream %s: %s: %s", path, resp.Status, string(errBody))
	}

	var frames []json.RawMessage
	var transcript bytes.Buffer

	// Read Connect-framed messages.
	reader := io.LimitReader(resp.Body, 64<<20)
	for {
		var flags byte
		if err := binary.Read(reader, binary.BigEndian, &flags); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return frames, transcript.Bytes(), fmt.Errorf("read frame flag: %w", err)
		}

		var length uint32
		if err := binary.Read(reader, binary.BigEndian, &length); err != nil {
			return frames, transcript.Bytes(), fmt.Errorf("read frame length: %w", err)
		}

		if length > 16<<20 {
			return frames, transcript.Bytes(), fmt.Errorf("frame too large: %d bytes", length)
		}

		payload := make([]byte, length)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return frames, transcript.Bytes(), fmt.Errorf("read frame payload: %w", err)
		}

		transcript.Write(payload)
		transcript.WriteByte('\n')

		// flags 0x02 is end-of-stream trailer
		if flags == 0x02 {
			break
		}
		// flags 0x00 is a normal data frame
		if flags != 0x00 {
			continue
		}

		frames = append(frames, json.RawMessage(payload))
	}

	return frames, transcript.Bytes(), nil
}
